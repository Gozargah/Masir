package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/localdns"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var namesResolve = localdns.NamesResolve // replaced in tests

type connectionState struct {
	generation                       uint64
	resultUntil                      time.Time
	testing, checked                 bool
	internetOK, proxyOK, proxyTested bool
	namesFail                        bool // host names don't resolve inside the tunnel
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
	case !s.checked || s.identity != a.connectionIdentity():
		if !a.wantsOn() {
			return "Disconnected", false
		}
		return "Connection not checked", false
	case s.proxyOK && s.namesFail:
		return "The proxy works, but host names don't resolve", false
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
	tun := a.status.GetTunRunning()
	a.connection.testing = true
	a.trackStarConnection()
	a.async(func() {
		// One budget for the whole check; the daemon answers a probe within less than that.
		ctx, cancel := context.WithTimeout(context.Background(), limits.Action)
		defer cancel()
		probe := func(config string) bool {
			r, err := a.d.TestLatency(ctx, &pb.TestLatencyRequest{XrayConfigJson: config})
			return err == nil && r != nil && r.GetError() == ""
		}
		// The internet probe looks names up outside the tunnel, so it works without these. Asked
		// beside the probes, since a name that doesn't resolve takes seconds to say so.
		names := make(chan bool, 1)
		go func() { names <- tun && !namesResolve(ctx) }()
		proxy := make(chan bool, 1)
		go func() { proxy <- proxyConfig != "" && probe(proxyConfig) }()
		internetOK := probe(`{"outbounds":[{"protocol":"freedom"}]}`)
		proxyOK, namesFail := <-proxy, <-names
		a.postUI(func() {
			a.connection.testing = false
			defer a.trackStarConnection()
			if generation != a.connection.generation || identity != a.connectionIdentity() || !a.reachable {
				return
			}
			hold := 3 * time.Second
			if !internetOK || !proxyOK || namesFail {
				hold = 5 * time.Second
			}
			a.connection = connectionState{resultUntil: time.Now().Add(hold), generation: generation, checked: true, internetOK: internetOK, proxyOK: proxyOK, proxyTested: proxyConfig != "", namesFail: namesFail, identity: identity}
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
	if a.connection.proxyOK && a.connection.namesFail {
		return "Host names don't resolve" // the tooltip says that the proxy works
	}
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
