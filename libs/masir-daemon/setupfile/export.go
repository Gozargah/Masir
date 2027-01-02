package setupfile

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Setting is one of the daemon's settings under the name the command line gives it.
type Setting struct {
	Key   string
	Value any
}

// SettingsOf lists the settings a file can have. What `masir connect` and `disconnect`
// decide isn't one of them.
func SettingsOf(s *pb.Settings) []Setting {
	list := func(v []string) []string { return append([]string{}, v...) }
	mode, channel := "direct", "stable"
	if s.GetFallback() == pb.Fallback_FALLBACK_PROXY {
		mode = "proxy"
	}
	if s.GetUpdateChannel() == pb.UpdateChannel_UPDATE_CHANNEL_BETA {
		channel = "beta"
	}
	return []Setting{
		{"routingMode", mode},
		{"mixedPort", s.GetProxyPort()},
		{"rulesEnabled", s.GetRulesEnabled()},
		{"allowLan", s.GetAllowLan()},
		{"alwaysOnProxy", s.GetAlwaysOnProxy()},
		{"subInterval", s.GetSubIntervalMinutes()},
		{"dohDns", s.GetDohDns()},
		{"dnsServers", list(s.GetDnsServers())},
		{"logLevel", cmp.Or(s.GetXrayLogLevel(), "warning")},
		{"analytics", s.GetAnalytics()},
		{"gateway", s.GetTunGateway()},
		{"updateChannel", channel},
	}
}

// Export reads the whole setup of the daemon c talks to. Settings at their default are left
// out unless all is set. notes say what in the file won't work elsewhere, or couldn't be
// described at all.
func Export(ctx context.Context, c pb.DaemonServiceClient, allSettings bool) (f *File, notes []string, err error) {
	status, err := c.GetStatus(ctx, &pb.GetStatusRequest{})
	if err != nil {
		return nil, nil, err
	}
	settings, err := c.GetSettings(ctx, &pb.GetSettingsRequest{})
	if err != nil {
		return nil, nil, err
	}
	all, err := c.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: true, ProviderOrder: true})
	if err != nil {
		return nil, nil, err
	}
	outbounds, err := c.ListOutbounds(ctx, &pb.ListOutboundsRequest{})
	if err != nil {
		return nil, nil, err
	}
	inbounds, err := c.ListInbounds(ctx, &pb.ListInboundsRequest{})
	if err != nil {
		return nil, nil, err
	}
	rules, err := c.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
	if err != nil {
		return nil, nil, err
	}
	active, err := c.GetActiveConfig(ctx, &pb.GetActiveConfigRequest{})
	if err != nil {
		return nil, nil, err
	}

	// Every section is there, even when empty: this is all there is.
	f = &File{Version: Version, Settings: map[string]json.RawMessage{}, Subscriptions: []Subscription{},
		Servers: []Server{}, Outbounds: items(outbounds.Outbounds), Inbounds: items(inbounds.Inbounds), Rules: []Rule{}}
	note := func(format string, a ...any) { notes = append(notes, fmt.Sprintf(format, a...)) }

	if n := len(all.FailedSubscriptionIds); n > 0 {
		note("the daemon can't read %d of the saved subscriptions, so this file doesn't have it all. `masir logs` says which.", n)
	}
	defaults := SettingsOf(settings.Defaults)
	for i, s := range SettingsOf(settings.Settings) {
		raw, err := json.Marshal(s.Value)
		if err != nil {
			return nil, nil, err
		}
		def, _ := json.Marshal(defaults[i].Value)
		if string(raw) == string(def) && !allSettings {
			continue
		}
		f.Settings[s.Key] = raw
	}
	// The person's own list isn't there while it is empty, but a rule can still name it.
	sources := []Source{{ID: subs.LocalID, Own: true}}
	edited := false
	for _, s := range all.Subscriptions {
		from := Source{ID: s.Id, Name: s.Name}
		for _, c := range s.Configs {
			from.Servers = append(from.Servers, Entry{ID: c.Id, Name: c.Name, EditedFrom: c.EditedFrom})
			edited = edited || c.EditedFrom != ""
		}
		if !s.Local {
			sources = append(sources, from)
			f.Subscriptions = append(f.Subscriptions, Subscription{Name: s.Name, URL: s.Url, Interval: s.CustomUpdateIntervalMinutes})
			continue
		}
		sources[0].Servers = from.Servers
		for _, own := range s.Configs {
			res, err := c.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: s.Id, ConfigId: own.Id})
			if err != nil {
				return nil, nil, err
			}
			doc := cmp.Or(res.Json, own.OutboundJson)
			if !json.Valid([]byte(doc)) {
				return nil, nil, fmt.Errorf("the daemon has no settings for your server %q", own.Name)
			}
			f.Servers = append(f.Servers, Server{Name: own.Name, Config: json.RawMessage(doc)})
		}
	}
	if edited {
		note("your changes to the servers of a subscription aren't in this file, which uses the provider's versions of them. Copy an edited server to My Servers to take it along.")
	}
	for _, r := range rules.Rules {
		out := Rule{Name: r.RuleTag, Match: json.RawMessage(r.RuleJson), Disabled: r.Disabled}
		if r.Disabled {
			out.DisabledReason = r.DisabledReason
		}
		if pinned, ok := strings.CutPrefix(r.Target, "config:"); ok {
			subID, serverID, _ := strings.Cut(pinned, "/")
			ref, here := Describe(sources, subID, serverID, r.TargetName)
			if !here {
				note("rule %q is pinned to %s, which isn't there any more. Change its via before you apply this elsewhere.", r.RuleTag, ref)
			}
			out.Via, out.IfMissing = &ref, "block"
			if r.WhenMissing == pb.MissingServer_MISSING_SERVER_USE_SELECTED {
				out.IfMissing = "proxy"
			}
		} else {
			out.Target = r.Target
		}
		f.Rules = append(f.Rules, out)
	}
	if active.ConfigId != "" {
		if ref, here := Describe(sources, active.SubscriptionId, active.ConfigId, ""); here {
			f.Active = &ref
		} else {
			note("the active server %s isn't in its subscription any more, so this file doesn't name it.", strconv.Quote(status.Status.GetActiveConfigName()))
		}
	}
	return f, notes, nil
}

func items(have []*pb.TaggedConfig) []Item {
	out := make([]Item, 0, len(have))
	for _, t := range have {
		out = append(out, Item{Tag: t.Tag, Config: WithoutTag([]byte(t.Json))})
	}
	return out
}

// WithoutTag drops the tag from an inbound's or outbound's JSON: the item has its own.
func WithoutTag(raw []byte) json.RawMessage {
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return raw
	}
	delete(o, "tag")
	out, err := json.Marshal(o)
	if err != nil {
		return raw
	}
	return out
}
