package compose

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/warp"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

// Exit turns the exit hop on. Proxied traffic then leaves through it or not at all.
type Exit struct {
	Device *warp.Device // nil when the device can't be read: nothing leaves until it can
	Over   warp.Transport
}

// ErrExitServer means the selected server can't carry the exit hop.
var ErrExitServer = errors.New("the exit hop doesn't work with this server")

// exitOutbounds builds the exit hop behind the selected server, and what else it needs to
// reach that server. rule is nil when it needs no route.
//
// The hop's dialerProxy has to name an outbound. A plain server is one. A profile isn't: its
// router picks a server for each connection, by the provider's rules, balancers and health
// checks. So the hop dials a loopback that hands its connection to that router. Naming one of
// the profile's servers instead would keep the hop on it after it stopped answering.
func exitOutbounds(in Input, server profileTarget) (outbounds []any, rule obj, err error) {
	blocked := obj{"tag": xray.ExitTag, "protocol": "blackhole"}
	if len(in.Active) == 0 && in.ActiveProfile == nil {
		return []any{blocked}, nil, nil
	}
	dialer := server.tag
	if in.ActiveProfile != nil {
		digest, err := profileDigest(in.ActiveProfile)
		if err != nil {
			return nil, nil, err
		}
		dialer = xray.ExitServerPrefix + digest
		outbounds = append(outbounds, obj{"tag": dialer, "protocol": "loopback", "settings": obj{"inboundTag": xray.ExitServerTag}})
		rule = obj{"ruleTag": xray.ExitServerTag, "inboundTag": []string{xray.ExitServerTag}, "outboundTag": server.tag}
	}
	if _, err := ExitServer(in.Active, in.ActiveProfile); err != nil {
		return nil, nil, err
	}
	if in.Exit.Device == nil {
		return append(outbounds, blocked), rule, nil
	}
	hop, err := in.Exit.Device.Outbound(xray.ExitTag, dialer, in.Exit.Over)
	if err != nil {
		return nil, nil, err
	}
	return append(outbounds, hop), rule, nil
}

// ExitServer refuses a selection the hop can't go through, and reports whether that one may
// carry UDP. An HTTP proxy never does. Many other servers drop it by their own settings, which
// only trying shows.
func ExitServer(active json.RawMessage, profile *subs.OutboundProfile) (udp bool, err error) {
	servers, web := []json.RawMessage{active}, false
	if profile != nil {
		servers = profile.Outbounds
	}
	for _, raw := range servers {
		var o struct {
			Protocol string `json:"protocol"`
		}
		if json.Unmarshal(raw, &o) != nil {
			continue
		}
		switch strings.ToLower(o.Protocol) {
		case "", "freedom", "direct", "blackhole", "block", "dns", "loopback":
		case "http":
			web = true
		default:
			return true, nil
		}
	}
	if !web {
		return false, fmt.Errorf("%w: its config has no proxy server in it", ErrExitServer)
	}
	return false, nil
}

// isActive reports whether c is the selected server.
func (in Input) isActive(subscriptionID string, c subs.Config) bool {
	return in.ActiveID != "" && c.ID == in.ActiveID && subscriptionID == in.ActiveSubscriptionID
}
