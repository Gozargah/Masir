package subs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	"github.com/xtls/libxray/share"
)

// Config is one server a subscription provides.
type Config struct {
	// SourceRef identifies the shared document in Subscription.Sources on disk.
	SourceRef string `json:"sourceRef,omitempty"`
	// SourceJSON retains the complete imported entry before runtime normalization.
	// Share links retain their converted outbound JSON. Older saved configs omit it.
	SourceJSON json.RawMessage `json:"sourceJson,omitempty"`
	// ID is the config's stable identity within its subscription. New entries start
	// with a content hash; a refresh keeps the previous ID when the provider
	// rotates the same logical entry's settings.
	ID       string           `json:"id"`
	Name     string           `json:"name"`
	Protocol string           `json:"protocol"`
	Address  string           `json:"address,omitempty"`
	Port     int              `json:"port,omitempty"`
	Network  string           `json:"network,omitempty"`
	Security string           `json:"security,omitempty"`
	Outbound json.RawMessage  `json:"outbound"` // untagged; whoever uses it picks the tag
	Profile  *OutboundProfile `json:"profile,omitempty"`
	Latency  *Latency         `json:"latency,omitempty"`
	// Warning says which setting the import had to leave out, when that may break it.
	Warning string `json:"warning,omitempty"`
	// EditedFrom marks a server the person edited, in a provider's subscription: it is the ID
	// of the provider's own version, which is listed after it unless the provider dropped it
	// (edit.go).
	EditedFrom string `json:"editedFrom,omitempty"`
}

type balancerSummary struct {
	strategy string
	members  uint32
}

// OutboundProfile preserves a server's dial dependencies or the provider's routing graph.
type OutboundProfile struct {
	Base             map[string]json.RawMessage `json:"base,omitempty"`
	Outbounds        []json.RawMessage          `json:"outbounds"`
	Routing          json.RawMessage            `json:"routing"`
	Observatory      json.RawMessage            `json:"observatory,omitempty"`
	BurstObservatory json.RawMessage            `json:"burstObservatory,omitempty"`
	Ingress          []ProfileIngress           `json:"ingress,omitempty"`
	DefaultBalancer  string                     `json:"defaultBalancer,omitempty"`

	summary *balancerSummary
}

// ProfileIngress describes a provider rule's inbound context without listener settings.
type ProfileIngress struct {
	Tag      string `json:"tag"`
	Protocol string `json:"protocol"`
}

var errNoConfigs = errors.New("subscription has no usable configs")

// utility outbounds that ride along in full configs but aren't servers.
var utilityProtocols = map[string]bool{"freedom": true, "blackhole": true, "dns": true, "loopback": true}

// Parse accepts xray JSON (an outbound, a list of outbounds, a full config, or a list of
// full configs) or share links (vless://, vmess://, trojan://, ss://, hysteria2://...,
// plain or base64). Configs Xray can't build are dropped.
func Parse(body []byte) ([]Config, error) {
	configs, _, err := parse(body)
	return configs, err
}

// parse is Parse that also reports the servers it dropped.
func parse(body []byte) ([]Config, skipList, error) {
	var skipped skipList
	text := strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff"))
	var named []namedOutbound
	var err error
	switch {
	case strings.HasPrefix(text, "["):
		named, err = parseJSONArray(text, &skipped)
	case strings.HasPrefix(text, "{"):
		named, err = parseJSONObject(json.RawMessage(text), &skipped)
	default:
		named, err = parseShareLinks(text, &skipped)
	}
	if err != nil {
		return nil, skipList{}, err
	}

	out := make([]Config, 0, len(named))
	seen := map[string]bool{}
	var validationErr error
	for _, n := range named {
		protocol, name := str(n.raw["protocol"]), n.name
		if name == "" {
			name = str(n.raw["tag"])
		}
		c, err := newConfig(n)
		if err != nil {
			skipped.skipJSON(name, protocol, err)
			if validationErr == nil {
				validationErr = err
			}
			continue
		}
		if seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	if len(out) == 0 {
		switch {
		case skipped.count > 0 && skipped.entries[0].Reason != badSettings:
			return nil, skipList{}, fmt.Errorf("%w: %s %s", errNoConfigs, failure.FirstSkipped, skipped.entries[0].Reason)
		case validationErr != nil:
			return nil, skipList{}, fmt.Errorf("%w: %v", errNoConfigs, validationErr)
		}
		return nil, skipList{}, errNoConfigs
	}
	return out, skipped, nil
}

type namedOutbound struct {
	source    json.RawMessage
	sourceRef string
	name      string
	raw       map[string]json.RawMessage
	profile   *OutboundProfile
	warning   string
}

func parseJSONArray(text string, skipped *skipList) ([]namedOutbound, error) {
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(text), &items); err != nil {
		return nil, fmt.Errorf("subscription JSON: %w", err)
	}
	var out []namedOutbound
	for _, it := range items {
		n, err := parseJSONObject(it, skipped)
		if err != nil {
			skipped.skipDocument(it, err)
			continue // one odd entry shouldn't sink the rest
		}
		out = append(out, n...)
	}
	return out, nil
}

// parseJSONObject handles a single outbound, a full config (one server, named by
// "remarks"), or a bare {"outbounds": [...]} list where every server counts.
func parseJSONObject(raw json.RawMessage, skipped *skipList) ([]namedOutbound, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, fmt.Errorf("subscription JSON: %w", err)
	}
	if err := normalizeRuntimeKeys(obj); err != nil {
		return nil, err
	}
	if _, ok := obj["protocol"]; ok {
		profile, err := dialerProfile(obj, []map[string]json.RawMessage{obj})
		return []namedOutbound{{raw: obj, profile: profile, source: append(json.RawMessage(nil), raw...)}}, err
	}
	outsRaw, ok := obj["outbounds"]
	if !ok {
		return nil, errors.New("subscription JSON has no outbounds")
	}
	// Runtime settings make this a full config. Provider-only metadata still
	// accompanies an outbound list without changing how servers are selected.
	fullConfig := false
	for key := range obj {
		switch strings.ToLower(key) {
		case "remarks", "inbounds", "routing", "log", "dns", "policy", "api", "metrics", "stats", "reverse", "fakedns", "observatory", "burstobservatory", "transport", "env", "version", "geodata":
			fullConfig = true
		}
	}
	if !fullConfig {
		var entries []json.RawMessage
		if err := json.Unmarshal(outsRaw, &entries); err != nil {
			return nil, fmt.Errorf("subscription JSON outbounds: %w", err)
		}
		outs := make([]map[string]json.RawMessage, len(entries))
		for i, entry := range entries {
			if err := json.Unmarshal(entry, &outs[i]); err != nil {
				return nil, fmt.Errorf("subscription JSON outbounds: %w", err)
			}
		}
		var list []namedOutbound
		for i, o := range outs {
			if !utilityProtocols[str(o["protocol"])] {
				profile, err := dialerProfile(o, outs)
				if err != nil {
					skipped.skipDocument(entries[i], err)
					continue
				}
				source := entries[i]
				if profile != nil || len(obj) > 1 {
					source = raw
				}
				list = append(list, namedOutbound{raw: o, profile: profile, source: source})
			}
		}
		return list, nil
	}
	var outs []map[string]json.RawMessage
	if err := json.Unmarshal(outsRaw, &outs); err != nil {
		return nil, fmt.Errorf("subscription JSON outbounds: %w", err)
	}

	main := pickMainOutbound(outs)
	if main == nil {
		return nil, errors.New("full config has no outbound")
	}
	profile, err := parseOutboundProfile(obj, outsRaw)
	if err != nil {
		return nil, err
	}
	return []namedOutbound{{name: str(obj["remarks"]), raw: main, profile: profile, source: append(json.RawMessage(nil), raw...)}}, nil
}

// pickMainOutbound prefers the outbound tagged "proxy", else the first real server.
func pickMainOutbound(outs []map[string]json.RawMessage) map[string]json.RawMessage {
	for _, o := range outs {
		if str(o["tag"]) == "proxy" {
			return o
		}
	}
	for _, o := range outs {
		if !utilityProtocols[str(o["protocol"])] {
			return o
		}
	}
	if len(outs) > 0 {
		return outs[0]
	}
	return nil
}

// parseShareLinks handles v2rayN-style vmess here and hands every other link to libXray.
func parseShareLinks(text string, skipped *skipList) ([]namedOutbound, error) {
	if !strings.Contains(text, "://") {
		decoded, err := decodeBase64(text)
		if err != nil || !strings.Contains(decoded, "://") {
			return nil, errors.New("unrecognized subscription format")
		}
		text = decoded
	}

	var out, converted []namedOutbound
	links := false
	for line := range strings.SplitSeq(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		scheme, _, found := strings.Cut(line, "://")
		if !found || strings.ContainsAny(scheme, " \t#") {
			continue // blank, a comment or a text header
		}
		if n, ok, err := parseVMessQR(line); ok {
			links = true
			if err != nil {
				skipped.add(n.name, "vmess", badSettings)
				continue
			}
			out = append(out, n)
			continue
		}
		before := skipped.count
		if linkSchemes[scheme] {
			links = true
			// One at a time: libXray drops the links it can't use without saying which.
			if n, err := convertLink(line); err == nil {
				converted = append(converted, n...)
				continue
			}
		}
		skipped.skipLink(line)
		links = links || skipped.count > before
	}
	if !links {
		return nil, errors.New("unrecognized subscription format")
	}
	return append(out, converted...), nil
}

func convertLink(line string) ([]namedOutbound, error) {
	raw, err := share.ConvertShareLinksToXrayJson(line, "")
	if err != nil {
		return nil, err
	}
	var doc struct {
		Outbounds []map[string]json.RawMessage `json:"outbounds"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var out []namedOutbound
	for _, o := range doc.Outbounds {
		out = append(out, namedOutbound{raw: o, warning: linkWarning(line)}) // libXray puts the link's #remark in tag
	}
	return out, nil
}

func newConfig(n namedOutbound) (Config, error) {
	o := n.raw
	source := n.source
	if len(source) == 0 {
		source, _ = json.Marshal(o)
	}
	name := n.name
	if name == "" {
		name = str(o["tag"])
	}
	delete(o, "tag")
	if err := stripDialerProxy(o); err != nil {
		return Config{}, err
	}

	outbound, err := json.Marshal(o)
	if err != nil {
		return Config{}, err
	}
	if err := xray.ValidateOutbound(outbound); err != nil {
		return Config{}, err
	}

	c := Config{
		SourceJSON: source,
		SourceRef:  n.sourceRef,
		ID:         configID(outbound),
		Name:       CleanText(name),
		Protocol:   str(o["protocol"]),
		Outbound:   outbound,
		Profile:    n.profile,
		Warning:    n.warning,
	}
	if c.Profile != nil {
		encoded, err := json.Marshal(c.Profile)
		if err != nil {
			return Config{}, err
		}
		c.ID = configID(encoded)
	}
	c.Address, c.Port = serverAddress(o["settings"])
	if streamRaw := o["streamSettings"]; len(streamRaw) > 0 {
		var stream struct {
			Network  string `json:"network"`
			Security string `json:"security"`
		}
		_ = json.Unmarshal(streamRaw, &stream)
		c.Network, c.Security = stream.Network, stream.Security
	}
	if c.Network == "" || c.Network == "raw" { // xray renamed tcp to raw; users know it as tcp
		c.Network = "tcp"
	}
	if c.Security == "" {
		c.Security = "none"
	}
	if c.Name == "" {
		c.Name = fallbackName(c)
	}
	return c, nil
}

// fallbackName names a server whose provider didn't.
func fallbackName(c Config) string {
	return CleanText(fmt.Sprintf("%s %s:%d", c.Protocol, c.Address, c.Port))
}

func stripDialerProxy(o map[string]json.RawMessage) error {
	var streamKey string
	for key := range o {
		if !strings.EqualFold(key, "streamSettings") {
			continue
		}
		if streamKey != "" {
			return fmt.Errorf("subscription repeats streamSettings")
		}
		streamKey = key
	}
	if streamKey == "" {
		return nil
	}
	stripped, changed, err := stripDialers(o[streamKey])
	if err != nil {
		return err
	}
	if changed {
		o[streamKey] = stripped
	}
	return nil
}

// configID hashes the canonical content new entries are identified by. A refresh
// preserves an earlier ID for the same logical entry (reconcileConfigIDs), so the
// hash is a content fingerprint, not the identity once something refers to the ID.
func configID(outbound json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(outbound))
	dec.UseNumber()
	var v any
	_ = dec.Decode(&v)
	canon, _ := json.Marshal(v) // map keys marshal sorted
	sum := sha256.Sum256(canon)
	return hex.EncodeToString(sum[:6])
}

// configContentID is the content fingerprint of an existing config, recomputed
// without trusting its stable assigned ID.
func configContentID(c Config) string {
	if c.Profile != nil {
		if encoded, err := json.Marshal(c.Profile); err == nil {
			return configID(encoded)
		}
	}
	return configID(c.Outbound)
}

// ContentID returns the config's current runtime-settings fingerprint.
func (c Config) ContentID() string { return configContentID(c) }

// serverAddress finds the server in the shapes Xray accepts: vnext, servers, or flat.
func serverAddress(settings json.RawMessage) (string, int) {
	var s struct {
		Address any `json:"address"`
		Port    any `json:"port"`
		Vnext   []struct {
			Address any `json:"address"`
			Port    any `json:"port"`
		} `json:"vnext"`
		Servers []struct {
			Address any `json:"address"`
			Port    any `json:"port"`
		} `json:"servers"`
	}
	if json.Unmarshal(settings, &s) != nil {
		return "", 0
	}
	switch {
	case len(s.Vnext) > 0:
		return anyString(s.Vnext[0].Address), anyInt(s.Vnext[0].Port)
	case len(s.Servers) > 0:
		return anyString(s.Servers[0].Address), anyInt(s.Servers[0].Port)
	default:
		return anyString(s.Address), anyInt(s.Port)
	}
}

func str(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

func anyString(v any) string {
	s, _ := v.(string)
	return s
}

func anyInt(v any) int {
	switch p := v.(type) {
	case float64:
		return int(p)
	case string:
		n, _ := strconv.Atoi(p)
		return n
	}
	return 0
}

func sourceID(raw json.RawMessage) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

var runtimeFieldMap = map[string]string{
	"protocol":         "protocol",
	"remarks":          "remarks",
	"inbounds":         "inbounds",
	"outbounds":        "outbounds",
	"routing":          "routing",
	"log":              "log",
	"dns":              "dns",
	"policy":           "policy",
	"api":              "api",
	"metrics":          "metrics",
	"stats":            "stats",
	"reverse":          "reverse",
	"fakedns":          "fakedns",
	"observatory":      "observatory",
	"burstobservatory": "burstObservatory",
	"transport":        "transport",
	"env":              "env",
	"version":          "version",
	"geodata":          "geodata",
}

// Normalize only recognized config fields. Provider metadata and dictionary
// keys are not Xray struct fields and retain their original spelling.
func normalizeRuntimeKeys(object map[string]json.RawMessage) error {
	var seen map[string]string
	var renames [][2]string
	for key := range object {
		canonical, ok := runtimeFieldMap[strings.ToLower(key)]
		if !ok {
			continue
		}
		if seen == nil {
			seen = make(map[string]string, 4)
		}
		if _, dup := seen[canonical]; dup {
			return fmt.Errorf("subscription repeats %s field", canonical)
		}
		seen[canonical] = key
		if key != canonical {
			renames = append(renames, [2]string{key, canonical})
		}
	}
	for _, r := range renames {
		object[r[1]] = object[r[0]]
		delete(object, r[0])
	}
	return nil
}
