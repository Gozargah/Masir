package xray

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xtls/xray-core/app/router"
	"github.com/xtls/xray-core/infra/conf"
)

const (
	apiInboundTag = "masir-api"
)

// item is one outbound or rule. JSON is re-marshalled, so byte equality means "same config".
type item struct {
	Tag  string
	JSON json.RawMessage
}

// Profile is an Xray config split into the part that needs a restart (base)
// and the parts that can change live through the API (inbounds, outbounds, rules).
type Profile struct {
	base              map[string]json.RawMessage // everything except inbounds, outbounds and the live routing parts
	inbounds          []item
	outbounds         []item
	rules             []item
	balancers         json.RawMessage // the fallback balancer followed by any provider balancers
	providerBalancers json.RawMessage
	scopes            map[string]json.RawMessage
	observers         []map[string]json.RawMessage
	fallback          fallback // where that balancer points, i.e. the routing mode
	hash              string   // of base
}

// fallback is the catch-all's balancer and the outbound it should send traffic to.
// Switching it is one SetOverrideTarget call; none of the config is rewritten.
type fallback struct {
	balancer string
	target   string
}

func ParseProfile(raw []byte, managedLogPaths ...string) (*Profile, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("config is not valid JSON (strip comments first): %w", err)
	}
	sanitizeProfileGlobals(top, managedLogPaths...)
	p := &Profile{base: top}

	if v, ok := top["inbounds"]; ok {
		items, err := parseItems(v, "tag", "inbound", "masir-inbound-")
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			if it.Tag == apiInboundTag {
				return nil, fmt.Errorf("inbound tag %q is reserved", apiInboundTag)
			}
		}
		p.inbounds = items
		delete(top, "inbounds")
	}

	if v, ok := top["outbounds"]; ok {
		items, err := parseItems(v, "tag", "outbound", "")
		if err != nil {
			return nil, err
		}
		p.outbounds = items
		delete(top, "outbounds")
	}

	if v, ok := top["routing"]; ok {
		var routing map[string]json.RawMessage
		if err := json.Unmarshal(v, &routing); err != nil {
			return nil, err
		}
		if r, ok := routing["rules"]; ok {
			items, err := parseItems(r, "ruleTag", "rule", "masir-rule-")
			if err != nil {
				return nil, err
			}
			p.rules = items
			delete(routing, "rules")
		}
		// Balancers can be replaced with the full routing table. The synthetic
		// fallback can also be retargeted on its own.
		if b, ok := routing["balancers"]; ok {
			p.balancers = b
			p.fallback = parseFallback(b)
			var entries []json.RawMessage
			if err := json.Unmarshal(b, &entries); err != nil {
				return nil, fmt.Errorf("decode balancers: %w", err)
			}
			if len(entries) > 1 {
				p.providerBalancers = marshal(entries[1:])
			}
			delete(routing, "balancers")
		}
		top["routing"] = marshal(routing)
	}

	if raw := top["masirProfileRoutes"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &p.scopes); err != nil {
			return nil, fmt.Errorf("decode provider route tables: %w", err)
		}
		delete(top, "masirProfileRoutes")
	}
	if raw := top["masirObservers"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &p.observers); err != nil {
			return nil, fmt.Errorf("decode managed observers: %w", err)
		}
		delete(top, "masirObservers")
	}
	for _, key := range []string{"observatory", "burstObservatory"} {
		if raw := top[key]; len(raw) != 0 {
			p.observers = append(p.observers, map[string]json.RawMessage{key: raw})
			delete(top, key)
		}
	}

	fingerprint := make(map[string]json.RawMessage, len(top))
	for key, value := range top {
		fingerprint[key] = value
	}
	if raw := top["dns"]; len(raw) > 0 {
		fingerprint["dns"] = dnsPolicy(raw)
	}
	sum := sha256.Sum256(marshal(fingerprint)) // map keys marshal sorted, so this is stable
	p.hash = hex.EncodeToString(sum[:])
	return p, nil
}

// parseFallback reads the balancer compose builds: one balancer whose selector is the
// outbound the catch-all currently takes. Nothing else in the config is balanced.
func parseFallback(raw json.RawMessage) fallback {
	var list []struct {
		Tag      string   `json:"tag"`
		Selector []string `json:"selector"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return fallback{}
	}
	for _, b := range list {
		if b.Tag != "" && len(b.Selector) > 0 {
			return fallback{balancer: b.Tag, target: b.Selector[0]}
		}
	}
	return fallback{}
}

// sanitizeProfileGlobals strips process and file settings a provider could use to
// run code or touch files as the daemon user, even if a raw config bypasses compose.
func sanitizeProfileGlobals(top map[string]json.RawMessage, managedLogPaths ...string) {
	for key, value := range top {
		switch strings.ToLower(key) {
		case "env", "geodata":
			delete(top, key)
		case "log":
			sanitized, ok := sanitizeProfileLog(value, managedLogPaths...)
			if ok {
				top[key] = sanitized
			}
		}
	}
}

func sanitizeProfileLog(raw json.RawMessage, managedLogPaths ...string) (json.RawMessage, bool) {
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
		return raw, false
	}
	changed := false
	for key, value := range entries {
		switch strings.ToLower(key) {
		case "access":
			var path string
			if json.Unmarshal(value, &path) == nil && path != "" && path != "none" {
				entries[key] = json.RawMessage(`"none"`)
				changed = true
			}
		case "error":
			var path string
			if json.Unmarshal(value, &path) == nil && path != "" && path != "none" && !managedLogPath(path, managedLogPaths...) {
				entries[key] = json.RawMessage(`"none"`)
				changed = true
			}
		}
	}
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(entries)
	if err != nil {
		return raw, false
	}
	return out, true
}

// parseItems decodes a JSON array of objects and makes sure each has a unique tag.
// Rules from subscriptions usually have no ruleTag, and we need one to remove them later.
func parseItems(raw json.RawMessage, tagKey, what, autoPrefix string) ([]item, error) {
	var objs []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &objs); err != nil {
		return nil, err
	}
	out := make([]item, 0, len(objs))
	seen := map[string]bool{}
	for i, o := range objs {
		var tag string
		if t, ok := o[tagKey]; ok {
			_ = json.Unmarshal(t, &tag)
		}
		if tag == "" {
			if autoPrefix == "" {
				return nil, fmt.Errorf("%s #%d has no %q", what, i, tagKey)
			}
			tag = fmt.Sprintf("%s%d", autoPrefix, i)
			o[tagKey] = marshal(tag)
		}
		if seen[tag] {
			return nil, fmt.Errorf("duplicate %s tag %q", what, tag)
		}
		seen[tag] = true
		out = append(out, item{Tag: tag, JSON: marshal(o)})
	}
	return out, nil
}

// needsRestart: the base changed, or the first outbound (Xray's fallback) changed.
func (p *Profile) needsRestart(old *Profile) bool {
	return old == nil || p.hash != old.hash || firstTag(p.outbounds) != firstTag(old.outbounds)
}

// replacementRouting prepares a full table before any live state is changed.
func (p *Profile) replacementRouting(old *Profile) (*router.Config, error) {
	providerChanged := !bytes.Equal(p.providerBalancers, old.providerBalancers)
	providerRouting := len(p.providerBalancers) != 0 || len(old.providerBalancers) != 0 || len(p.scopes) != 0 || len(old.scopes) != 0
	// Rewriting rules one by one leaves traffic without any for a moment, and Xray sends
	// that direct. With an exit hop that would show the person's address.
	providerRouting = providerRouting || p.hasOutbound(ExitTag) || old.hasOutbound(ExitTag)
	if !providerChanged && (!providerRouting || sameItems(p.rules, old.rules)) {
		return nil, nil
	}
	var config conf.RouterConfig
	if raw := p.base["routing"]; len(raw) > 0 {
		if err := json.Unmarshal(raw, &config); err != nil {
			return nil, err
		}
	}
	config.RuleList = rawItems(p.rules)
	if err := json.Unmarshal(p.balancers, &config.Balancers); err != nil {
		return nil, err
	}
	for _, balancer := range config.Balancers {
		if balancer == nil {
			return nil, fmt.Errorf("empty balancer definition")
		}
	}
	return config.Build()
}

// bootstrap renders the data-plane config without Xray API services or listeners.
func (p *Profile) bootstrap() ([]byte, error) {
	top := make(map[string]json.RawMessage, len(p.base)+4)
	for k, v := range p.base {
		top[k] = v
	}

	delete(top, "api")
	if _, ok := top["stats"]; !ok {
		top["stats"] = json.RawMessage(`{}`)
	}
	// Counters for both inbounds and outbounds: inbounds measure app traffic;
	// outbounds measure per-server and per-outbound bytes.
	pol := map[string]json.RawMessage{}
	if raw, ok := top["policy"]; ok {
		if err := json.Unmarshal(raw, &pol); err != nil {
			return nil, fmt.Errorf("decode policy: %w", err)
		}
	}
	if pol == nil {
		pol = map[string]json.RawMessage{}
	}
	system := map[string]json.RawMessage{}
	if raw, ok := pol["system"]; ok {
		if err := json.Unmarshal(raw, &system); err != nil {
			return nil, fmt.Errorf("decode policy system: %w", err)
		}
	}
	if system == nil {
		system = map[string]json.RawMessage{}
	}
	for _, key := range []string{"statsInboundUplink", "statsInboundDownlink", "statsOutboundUplink", "statsOutboundDownlink"} {
		system[key] = json.RawMessage(`true`)
	}
	pol["system"] = marshal(system)
	top["policy"] = marshal(pol)

	top["inbounds"] = marshal(rawItems(p.inbounds))

	// Config order matters: the first outbound is the fallback when no rule matches.
	top["outbounds"] = marshal(rawItems(p.outbounds))

	// Management uses the embedded instance directly, outside user routing rules.
	routing := map[string]json.RawMessage{}
	if v, ok := top["routing"]; ok {
		if err := json.Unmarshal(v, &routing); err != nil {
			return nil, err
		}
	}
	rules := []json.RawMessage{}
	for _, r := range p.rules {
		rules = append(rules, r.JSON)
	}
	routing["rules"] = marshal(rules)
	if p.balancers != nil {
		routing["balancers"] = p.balancers
	}
	top["routing"] = marshal(routing)

	return json.Marshal(top)
}

// Marshal renders the profile as the user's xray.json: no API inbound, rule or service.
// ParseProfile(p.Marshal()) yields an equal profile, so writing it back never forces a restart.
func (p *Profile) Marshal() ([]byte, error) {
	top := make(map[string]json.RawMessage, len(p.base)+2)
	for k, v := range p.base {
		top[k] = v
	}
	if len(p.scopes) > 0 {
		top["masirProfileRoutes"] = marshal(p.scopes)
	}
	if len(p.observers) == 1 && len(p.observers[0]) == 1 {
		for key, value := range p.observers[0] {
			top[key] = value
		}
	} else if len(p.observers) > 0 {
		top["masirObservers"] = marshal(p.observers)
	}

	if len(p.inbounds) > 0 {
		top["inbounds"] = marshal(rawItems(p.inbounds))
	}
	if len(p.outbounds) > 0 {
		top["outbounds"] = marshal(rawItems(p.outbounds))
	}
	if v, ok := top["routing"]; ok || len(p.rules) > 0 || p.balancers != nil {
		routing := map[string]json.RawMessage{}
		if ok {
			if err := json.Unmarshal(v, &routing); err != nil {
				return nil, err
			}
		}
		routing["rules"] = marshal(rawItems(p.rules))
		if p.balancers != nil {
			routing["balancers"] = p.balancers
		}
		top["routing"] = marshal(routing)
	}
	return json.MarshalIndent(top, "", "  ")
}

func rawItems(items []item) []json.RawMessage {
	out := make([]json.RawMessage, len(items))
	for i, it := range items {
		out[i] = it.JSON
	}
	return out
}

// newItem forces tag into the object's tagKey, so the request's tag and the JSON never disagree.
func newItem(raw []byte, tagKey, tag string) (item, error) {
	var o map[string]json.RawMessage
	if err := json.Unmarshal(raw, &o); err != nil {
		return item{}, fmt.Errorf("not a JSON object: %w", err)
	}
	if o == nil {
		return item{}, fmt.Errorf("not a JSON object: null")
	}
	if tag == "" {
		if t, ok := o[tagKey]; ok {
			_ = json.Unmarshal(t, &tag)
		}
	}
	if tag == "" {
		return item{}, fmt.Errorf("%q is required", tagKey)
	}
	o[tagKey] = marshal(tag)
	return item{Tag: tag, JSON: marshal(o)}, nil
}

func firstTag(items []item) string {
	if len(items) == 0 {
		return ""
	}
	return items[0].Tag
}

func marshal(v any) json.RawMessage { b, _ := json.Marshal(v); return b } // inputs are already-valid JSON
