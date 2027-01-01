// Package setup plans what a setup file changes here. It only works on copies: the server
// applies and saves the outcome as one change, or drops it.
package setup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/setupfile"
	"google.golang.org/grpc/status"
)

// Want is a setup file with everything in it checked that can be judged by itself, and read
// the way the daemon keeps it.
type Want struct {
	*setupfile.File
	settings map[string]string // by key, as text
	servers  []subs.Config     // the person's own, as in File.Servers
}

// Read checks a file. check says whether the daemon can run a server of the person's own.
// Its problems are for the person who wrote the file, and hold no secrets.
func Read(ctx context.Context, f *setupfile.File, check func(subs.Config) error) (*Want, []string) {
	w := &Want{File: f, settings: map[string]string{}}
	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	for _, key := range slices.Sorted(maps.Keys(f.Settings)) {
		if key == retiredTunDNS {
			continue
		}
		s := settingCalled(key)
		if s == nil {
			i := slices.IndexFunc(settings, func(s setting) bool { return strings.EqualFold(s.key, key) })
			if i >= 0 {
				bad("settings: write %s as %q.", key, settings[i].key)
			} else {
				bad("settings: there is no setting called %q.", key)
			}
			continue
		}
		v, err := settingText(f.Settings[key])
		if err == nil && v == setupfile.Redacted {
			err = errRedacted
		}
		next := store.DefaultSettings()
		if err == nil {
			err = s.set(&next, v)
		}
		if err == nil {
			err = next.Validate()
		}
		if err != nil {
			bad("settings.%s: %s.", key, plain(err))
			continue
		}
		w.settings[key] = s.get(next)
	}

	urls := map[string]string{}
	for i := range f.Subscriptions {
		s := &f.Subscriptions[i]
		s.Name = subs.CleanText(s.Name)
		at := fmt.Sprintf("Subscription %q", s.Name)
		if s.Name == "" {
			at = fmt.Sprintf("Subscription number %d", i+1)
			bad("%s has no name.", at)
		}
		u, err := url.Parse(strings.TrimSpace(s.URL))
		switch {
		case s.URL == setupfile.Redacted:
			bad("%s: %v.", at, errRedacted)
			continue
		case s.URL == "":
			bad("%s has no url.", at)
			continue
		case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
			bad("%s: its url must start with http:// or https://.", at)
			continue
		}
		s.URL = u.String() // as it is saved
		if other, taken := urls[s.URL]; taken {
			bad("%s has the same url as %q.", at, other)
		}
		urls[s.URL] = s.Name
		if s.Interval != 0 {
			if err := store.ValidSubInterval(int(s.Interval)); err != nil {
				bad("%s: %s.", at, plain(err))
			}
		}
	}

	for i, s := range f.Servers {
		at := fmt.Sprintf("Server %q", s.Name)
		if s.Name == "" {
			at = fmt.Sprintf("Server number %d", i+1)
		}
		switch {
		case s.Link == setupfile.Redacted || setupfile.IsRedacted(s.Config):
			bad("%s: %v.", at, errRedacted)
			continue
		case (s.Link == "") == (len(s.Config) == 0):
			bad("%s needs a link or a config, and not both.", at)
			continue
		}
		c, err := readServer(ctx, s, check)
		if err != nil {
			bad("%s: %s.", at, plain(err))
			continue
		}
		w.servers = append(w.servers, c)
	}

	items := func(kind string, list []setupfile.Item) {
		tags := map[string]bool{}
		for i, it := range list {
			switch {
			case it.Tag == "":
				bad("%s number %d has no tag.", kind, i+1)
			case tags[it.Tag]:
				bad("%s %q is there twice.", kind, it.Tag)
			case setupfile.IsRedacted(it.Config):
				bad("%s %q: %v.", kind, it.Tag, errRedacted)
			}
			tags[it.Tag] = true
		}
	}
	items("Outbound", f.Outbounds)
	items("Inbound", f.Inbounds)

	names := map[string]bool{}
	for i := range f.Rules {
		r := &f.Rules[i]
		at := fmt.Sprintf("Rule %q", r.Name)
		switch {
		case strings.TrimSpace(r.Name) == "":
			at = fmt.Sprintf("Rule number %d", i+1)
			bad("%s has no name.", at)
		case names[r.Name]:
			bad("%s is there twice.", at)
		}
		names[r.Name] = true
		if why := matchProblem(r.Match); why != "" {
			bad("%s: %s.", at, why)
		}
		switch {
		case (r.Target == "") == (r.Via == nil):
			bad("%s needs a target or a via, and not both.", at)
		case r.Via != nil:
			if why := refProblem(*r.Via); why != "" {
				bad("%s: via %s.", at, why)
			}
		case strings.HasPrefix(r.Target, "config:"):
			bad("%s: a target can't be a server's id, which is another one on every machine. Name the server in via.", at)
		default:
			if _, err := store.ParseTarget(r.Target); err != nil {
				bad("%s: target is proxy, direct, block or outbound:<tag>.", at)
			}
		}
		switch {
		case r.IfMissing != "" && r.IfMissing != "block" && r.IfMissing != "proxy":
			bad("%s: ifMissing is block or proxy.", at)
		case r.IfMissing != "" && r.Via == nil:
			bad("%s: ifMissing is for a rule with a via.", at)
		}
		if r.DisabledReason != "" && !r.Disabled {
			bad("%s has a disabledReason, but it isn't disabled.", at)
		}
	}
	if f.Active != nil {
		if why := refProblem(*f.Active); why != "" {
			bad("active %s.", why)
		}
	}
	return w, problems
}

func readServer(ctx context.Context, s setupfile.Server, check func(subs.Config) error) (subs.Config, error) {
	text := []byte(s.Link)
	if len(s.Config) > 0 {
		text = s.Config
	}
	configs, skipped, err := subs.ParseLocal(ctx, text)
	if err != nil {
		return subs.Config{}, err
	}
	if n := len(configs) + skipped; n != 1 {
		return subs.Config{}, fmt.Errorf("it must describe one server, not %d", n)
	}
	c := configs[0]
	if name := subs.CleanText(s.Name); name != "" {
		c.Name = name
	}
	return c, check(c)
}

func matchProblem(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "it has no match"
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return "its match must be an object"
	}
	for _, k := range []string{"outboundTag", "balancerTag", "ruleTag"} {
		if _, ok := m[k]; ok {
			return "its match can't set " + k + "; use target, via and name"
		}
	}
	if len(m) == 0 {
		return "it needs at least one thing to match"
	}
	return ""
}

func refProblem(r setupfile.Ref) string {
	switch {
	case r.Server == "":
		return "names no server"
	case r.Number < 0:
		return "has a number below 1"
	}
	return ""
}

var errRedacted = errors.New("its secret was left out by `masir export --redact`; put it back, or remove this entry")

// plain is an error in the words for a person, without the class it carries for a caller.
func plain(err error) string {
	s := status.Convert(err).Message()
	for _, class := range []error{store.ErrInvalid, subs.ErrInvalid} {
		s = strings.TrimSuffix(s, ": "+class.Error())
	}
	return strings.TrimSuffix(s, ".")
}

// setting is one a file can have, on the state the daemon saves. The names and values are
// those of setupfile.SettingsOf, which writes them.
type setting struct {
	key  string
	get  func(store.Settings) string
	set  func(*store.Settings, string) error
	list bool
}

var settings = []setting{
	{key: "routingMode", get: func(s store.Settings) string { return string(s.Fallback) },
		set: func(s *store.Settings, v string) error {
			if s.Fallback = store.Fallback(strings.ToLower(v)); s.Fallback != store.FallbackProxy && s.Fallback != store.FallbackDirect {
				return errors.New("it is proxy or direct")
			}
			return nil
		}},
	numberSetting("mixedPort", func(s *store.Settings) *int { return &s.ProxyPort }),
	boolSetting("rulesEnabled", func(s *store.Settings) *bool { return &s.RulesEnabled }),
	boolSetting("allowLan", func(s *store.Settings) *bool { return &s.AllowLAN }),
	boolSetting("alwaysOnProxy", func(s *store.Settings) *bool { return &s.AlwaysOnProxy }),
	numberSetting("subInterval", func(s *store.Settings) *int { return &s.SubIntervalMinutes }),
	{key: "dohDns", get: func(s store.Settings) string { return s.DoHDNS },
		set: func(s *store.Settings, v string) error {
			// This means a second address, which url.Parse takes for part of the path.
			if strings.ContainsAny(v, ", \t\r\n") {
				return errors.New("it is one https:// URL, like https://1.1.1.1/dns-query")
			}
			s.DoHDNS = v
			return nil
		}},
	listSetting("dnsServers", func(s *store.Settings) *[]string { return &s.DNSServers }),
	{key: "logLevel", get: func(s store.Settings) string { return s.XrayLogLevel },
		set: func(s *store.Settings, v string) error {
			s.XrayLogLevel = store.NormalizeXrayLogLevel(v)
			return nil
		}},
	boolSetting("analytics", func(s *store.Settings) *bool { return &s.Analytics }),
	{key: "gateway", get: func(s store.Settings) string { return s.TunGateway },
		set: func(s *store.Settings, v string) error { s.TunGateway = v; return nil }},
	{key: "updateChannel", get: func(s store.Settings) string { return string(s.UpdateChannel) },
		set: func(s *store.Settings, v string) error {
			s.UpdateChannel = store.NormalizeUpdateChannel(v)
			return nil
		}},
}

// retiredTunDNS was a setting that nothing used. Files written while it existed can have it, and
// they still mean the same without it.
const retiredTunDNS = "tunDns"

func settingCalled(key string) *setting {
	if i := slices.IndexFunc(settings, func(s setting) bool { return s.key == key }); i >= 0 {
		return &settings[i]
	}
	return nil
}

func boolSetting(key string, at func(*store.Settings) *bool) setting {
	return setting{key: key,
		get: func(s store.Settings) string {
			if *at(&s) {
				return "on"
			}
			return "off"
		},
		set: func(s *store.Settings, v string) error {
			switch strings.ToLower(v) {
			case "true", "on", "yes":
				*at(s) = true
			case "false", "off", "no":
				*at(s) = false
			default:
				return errors.New("it is true or false")
			}
			return nil
		}}
}

func numberSetting(key string, at func(*store.Settings) *int) setting {
	return setting{key: key,
		get: func(s store.Settings) string { return strconv.Itoa(*at(&s)) },
		set: func(s *store.Settings, v string) error {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return errors.New("it is a whole number")
			}
			*at(s) = n
			return nil
		}}
}

func listSetting(key string, at func(*store.Settings) *[]string) setting {
	return setting{key: key, list: true,
		get: func(s store.Settings) string { return strings.Join(*at(&s), ", ") },
		set: func(s *store.Settings, v string) error {
			*at(s) = strings.FieldsFunc(v, func(r rune) bool { return strings.ContainsRune(", \t\r\n", r) })
			return nil
		}}
}

// settingText reads a setting's JSON value as text.
func settingText(raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	switch v := v.(type) {
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	case json.Number:
		return v.String(), nil
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			s, ok := x.(string)
			if !ok {
				return "", errors.New("a list holds only text")
			}
			parts[i] = s
		}
		return strings.Join(parts, ","), nil
	}
	return "", errors.New("it can't be empty or an object")
}
