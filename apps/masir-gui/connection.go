package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type connectionState struct {
	generation                       uint64
	resultUntil                      time.Time
	testing, checked                 bool
	internetOK, proxyOK, proxyTested bool
	identity                         connectionIdentity
}

// A successful check only describes this connection; changing servers or routes
// invalidates it, including when an in-flight check finishes after the change.
type connectionIdentity struct {
	startedAt            int64
	sub, config, address string
	content              string
	power, tun, proxy    bool
	fallback             pb.Fallback
	// The way out after the server: a check from before the hop came, went or broke says
	// nothing about the path now.
	exitHop     pb.ExitHop
	exitState   pb.ExitHopState
	exitCountry string
}

// samePath reports whether nothing but a registration came between c and next. A registration
// hides the hop's state while it lasts, and one that fails leaves the hop as it was.
func (c connectionIdentity) samePath(next connectionIdentity) bool {
	const registering = pb.ExitHopState_EXIT_HOP_STATE_REGISTERING
	if c.exitState == registering || next.exitState == registering {
		return c.sameServer(next)
	}
	return c == next
}

// sameServer is samePath whatever became of the hop's health.
func (c connectionIdentity) sameServer(next connectionIdentity) bool {
	c.exitState, c.exitCountry = next.exitState, next.exitCountry
	return c == next
}

func (a *app) activeConfigContentID() string {
	k, ok := a.activeKey()
	if !ok {
		return ""
	}
	if srv, found := a.subscriptions.byKey[k]; found {
		return srv.cfg.GetContentId()
	}
	return ""
}

func (a *app) connectionIdentity() connectionIdentity {
	st := a.status
	return connectionIdentity{
		startedAt: st.GetStartedAtMs(),
		sub:       st.GetActiveSubscriptionId(),
		config:    st.GetActiveConfigId(),
		address:   st.GetProxyAddress(),
		content:   a.activeConfigContentID(),
		power:     st.GetSettings().GetPower(),
		tun:       st.GetTunRunning(),
		proxy:     st.GetProxyRunning(),
		fallback:  st.GetSettings().GetFallback(),

		exitHop:     st.GetSettings().GetExitHop(),
		exitState:   st.GetExitHop().GetState(),
		exitCountry: st.GetExitHop().GetCountry(),
	}
}

func (a *app) connectionWarnings(p palette) {
	c := ui.Current()
	for i, warning := range a.connectionHealth(c.Now()) {
		ui.Column().Key(fmt.Sprintf("connection-warning-%d", i)).Style(style.Padding(8), style.Gap(4), style.Radius(cardRadius), style.Background(p.errorSurface)).Children(func() {
			label(warning, sizeCaption, 15, 500, p.errorC)
		})
	}
}

func (a *app) connectionHealth(now time.Time) []string {
	var warnings []string
	for _, sub := range a.subscriptions.subscriptions {
		if sub.Id != a.status.GetActiveSubscriptionId() {
			continue
		}
		u := sub.GetUsage()
		if u.GetExpireAtMs() > 0 && u.ExpireAtMs <= now.UnixMilli() {
			warnings = append(warnings, "Active subscription has expired.")
		}
		if u.GetTotalBytes() > 0 && (u.GetDownloadBytes() >= u.TotalBytes || u.GetUploadBytes() >= u.TotalBytes-u.GetDownloadBytes()) {
			warnings = append(warnings, "Active subscription has used all its traffic.")
		}
	}
	return warnings
}

func (a *app) connectionMessage() (string, bool) {
	s := a.connection
	switch {
	case !a.reachable:
		return "Waiting for daemon", false
	case s.testing:
		return "Checking…", false
	case a.connected() && a.exitHopIssue() != "":
		return a.exitHopIssue() + ". Proxied traffic is blocked", false
	case !s.checked || s.identity != a.connectionIdentity():
		if !a.wantsOn() {
			return "Disconnected", false
		}
		return "Connection not checked", false
	case s.internetOK && s.proxyOK:
		return "Internet & proxy are working", true
	case s.internetOK && !s.proxyTested:
		if a.connected() {
			return "Internet works · Proxy unavailable", false
		}
		return "Internet is working", true
	case s.internetOK:
		return "Internet works · Proxy failed", false
	case s.proxyOK:
		return "Proxy works · Internet failed", false
	default:
		return "Connection check failed", false
	}
}

// Probes use isolated Xray instances. The proxy probe dials the actual local
// listener; the UI reports outcomes rather than timings or raw RPC errors.
func (a *app) testConnection() {
	if a.connection.testing || !a.reachable {
		return
	}
	identity := a.connectionIdentity()
	generation := a.connection.generation
	proxyConfig := localProxyProbe(a.status)
	a.connection.testing = true
	a.trackStarConnection()
	a.async(func() {
		probe := func(config string) bool {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			r, err := a.d.TestLatency(ctx, &pb.TestLatencyRequest{XrayConfigJson: config})
			return err == nil && r != nil && r.GetError() == ""
		}
		internetOK := probe(`{"outbounds":[{"protocol":"freedom"}]}`)
		proxyOK := false
		if proxyConfig != "" {
			proxyOK = probe(proxyConfig)
		}
		a.postUI(func() {
			a.connection.testing = false
			defer a.trackStarConnection()
			if generation != a.connection.generation || identity != a.connectionIdentity() || !a.reachable {
				return
			}
			hold := 3 * time.Second
			if !internetOK || !proxyOK {
				hold = 5 * time.Second
			}
			a.connection = connectionState{resultUntil: time.Now().Add(hold), generation: generation, checked: true, internetOK: internetOK, proxyOK: proxyOK, proxyTested: proxyConfig != "", identity: identity}
			a.syncTrayMenu()
		})
	})
}

func localProxyProbe(st *pb.Status) string {
	if !st.GetProxyRunning() {
		return ""
	}
	host, portText, err := net.SplitHostPort(st.GetProxyAddress())
	if err != nil {
		return ""
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return ""
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	config := map[string]any{"outbounds": []any{map[string]any{"protocol": "socks", "settings": map[string]any{"servers": []any{map[string]any{"address": host, "port": port}}}}}}
	b, _ := json.Marshal(config)
	return string(b)
}

func (a *app) connectionResult() string {
	internet := "Internet failed"
	if a.connection.internetOK {
		internet = "Internet OK"
	}
	proxy := "Proxy failed"
	if !a.connection.proxyTested {
		proxy = "Proxy unavailable"
	} else if a.connection.proxyOK {
		proxy = "Proxy OK"
	}
	return internet + " · " + proxy
}
