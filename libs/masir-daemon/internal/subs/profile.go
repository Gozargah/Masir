package subs

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	"github.com/xtls/xray-core/infra/conf"
)

// parseOutboundProfile preserves a full provider config. Masir owns listeners;
// provider inbounds contribute metadata for translating routing predicates.
func parseOutboundProfile(obj map[string]json.RawMessage, outbounds json.RawMessage) (*OutboundProfile, error) {
	routing := obj["routing"]
	if len(routing) == 0 || string(routing) == "null" {
		routing = json.RawMessage(`{}`)
	}
	var layout conf.RouterConfig
	if err := json.Unmarshal(routing, &layout); err != nil {
		return nil, fmt.Errorf("subscription routing: %w", err)
	}

	profile := &OutboundProfile{
		Routing:          routing,
		Observatory:      obj["observatory"],
		BurstObservatory: obj["burstObservatory"],
	}
	profile.Base = make(map[string]json.RawMessage)
	for key, raw := range obj {
		switch strings.ToLower(key) {
		case "remarks", "inbounds", "outbounds", "routing", "observatory", "burstobservatory":
			continue
		// These global process/file settings are unsafe for an untrusted
		// subscription: Masir owns logging and geo data for its daemon.
		case "env", "geodata", "log":
			continue
		}
		// Metadata remains in Config.SourceJSON; only fields consumed by Xray
		// belong in the runtime baseline and its identity. Large provider notes
		// must not be duplicated, escaped and hashed on the runtime path.
		if !xrayConfigFields[strings.ToLower(key)] {
			continue
		}
		profile.Base[key] = raw
	}
	if err := json.Unmarshal(outbounds, &profile.Outbounds); err != nil {
		return nil, fmt.Errorf("subscription profile outbounds: %w", err)
	}
	if raw := obj["inbounds"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &profile.Ingress); err != nil {
			return nil, fmt.Errorf("subscription profile ingress: %w", err)
		}
	}
	if err := validateProfileRouting(profile, &layout); err != nil {
		return nil, err
	}
	profile.DefaultBalancer = defaultBalancer(layout.RuleList, profile.Ingress)
	profile.initSummary()
	return profile, nil
}

func validateProfileRouting(profile *OutboundProfile, layout *conf.RouterConfig) error {
	if layout.Script != "" {
		return fmt.Errorf("subscription profile uses a routing script")
	}
	tags := make(map[string]bool, len(profile.Outbounds))
	byTag := make(map[string]int, len(profile.Outbounds))
	outbounds := make([]map[string]json.RawMessage, len(profile.Outbounds))
	refsByIdx := make([][]string, len(profile.Outbounds))
	for i, raw := range profile.Outbounds {
		if err := json.Unmarshal(raw, &outbounds[i]); err != nil {
			return fmt.Errorf("invalid subscription profile outbound %d", i+1)
		}
		var tag string
		if tagRaw, ok := outbounds[i]["tag"]; ok {
			if err := json.Unmarshal(tagRaw, &tag); err != nil {
				return fmt.Errorf("invalid subscription profile outbound %d", i+1)
			}
		}
		if tag != "" {
			if tags[tag] {
				return fmt.Errorf("subscription profile outbound %d repeats a tag", i+1)
			}
			tags[tag] = true
			byTag[tag] = i
		}
		refs, err := dialerTargets(outbounds[i])
		if err != nil {
			return err
		}
		refsByIdx[i] = refs
		if err := xray.ValidateOutbound(raw); err != nil {
			return fmt.Errorf("invalid subscription profile outbound %d", i+1)
		}
	}
	// Verify every dialerProxy chain is acyclic and targets a known outbound in O(N).
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make([]uint8, len(profile.Outbounds))
	var visitChain func(int) error
	visitChain = func(idx int) error {
		switch state[idx] {
		case visiting:
			return fmt.Errorf("subscription has a cyclic dialerProxy chain")
		case visited:
			return nil
		}
		state[idx] = visiting
		for _, ref := range refsByIdx[idx] {
			nextIdx, ok := byTag[ref]
			if !ok {
				return fmt.Errorf("subscription dialerProxy targets unknown outbound %q", ref)
			}
			if err := visitChain(nextIdx); err != nil {
				return err
			}
		}
		state[idx] = visited
		return nil
	}
	for i := range profile.Outbounds {
		if len(refsByIdx[i]) > 0 && state[i] == unvisited {
			if err := visitChain(i); err != nil {
				return err
			}
		}
	}
	balancers := make(map[string]bool, len(layout.Balancers))
	for i, balancer := range layout.Balancers {
		if balancer == nil || balancers[balancer.Tag] {
			return fmt.Errorf("subscription profile balancer %d has a missing or repeated definition", i+1)
		}
		if _, err := balancer.Build(); err != nil {
			return fmt.Errorf("invalid subscription profile balancer %d", i+1)
		}
		if balancer.FallbackTag != "" && !tags[balancer.FallbackTag] {
			return fmt.Errorf("subscription profile balancer %d has an unknown fallback outbound", i+1)
		}
		matches := false
		for tag := range tags {
			for _, prefix := range balancer.Selectors {
				matches = matches || strings.HasPrefix(tag, prefix)
			}
		}
		if !matches {
			return fmt.Errorf("subscription profile balancer %d selects no outbound", i+1)
		}
		balancers[balancer.Tag] = true
	}
	for i, raw := range layout.RuleList {
		if err := xray.ValidateRule(raw); err != nil {
			return fmt.Errorf("invalid subscription profile rule %d", i+1)
		}
		var target struct {
			Outbound string `json:"outboundTag"`
			Balancer string `json:"balancerTag"`
		}
		if err := json.Unmarshal(raw, &target); err != nil {
			return fmt.Errorf("invalid subscription profile rule %d", i+1)
		}
		switch {
		case target.Balancer != "" && !balancers[target.Balancer]:
			return fmt.Errorf("subscription profile rule %d targets an unknown balancer", i+1)
		case target.Balancer == "" && !tags[target.Outbound]:
			return fmt.Errorf("subscription profile rule %d targets an unknown outbound", i+1)
		}
	}
	return nil
}

// defaultBalancer finds the provider's default for ordinary client ingress.
// Destination-specific rules remain in the profile and are evaluated before
// that default. Different client defaults are left for scoped routing.
type parsedDefaultRule struct {
	balancer string
	inbound  conf.StringList
	network  conf.StringList
}

func defaultBalancer(rules []json.RawMessage, ingress []ProfileIngress) string {
	var aliases []string
	for _, in := range ingress {
		switch strings.ToLower(in.Protocol) {
		case "socks", "http", "mixed", "tun":
			if in.Tag != "" {
				aliases = append(aliases, in.Tag)
			}
		}
	}
	if len(aliases) == 0 {
		aliases = []string{""}
	}
	parsed := make([]parsedDefaultRule, 0, len(rules))
	for _, raw := range rules {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			continue
		}
		onlyDefaultFields := true
		for field := range fields {
			switch strings.ToLower(field) {
			case "type", "ruletag", "outboundtag", "balancertag", "inboundtag", "network":
			default:
				onlyDefaultFields = false
			}
			if !onlyDefaultFields {
				break
			}
		}
		if !onlyDefaultFields {
			continue
		}
		var rule struct {
			Balancer string          `json:"balancerTag"`
			Inbound  conf.StringList `json:"inboundTag"`
			Network  conf.StringList `json:"network"`
		}
		if json.Unmarshal(raw, &rule) != nil {
			continue
		}
		parsed = append(parsed, parsedDefaultRule{
			balancer: rule.Balancer,
			inbound:  rule.Inbound,
			network:  rule.Network,
		})
	}
	var selected string
	for _, alias := range aliases {
		for _, network := range []string{"tcp", "udp"} {
			target := ""
			for _, rule := range parsed {
				if (len(rule.inbound) != 0 && !slices.Contains(rule.inbound, alias)) ||
					(len(rule.network) != 0 && !slices.Contains(rule.network, network)) {
					continue
				}
				target = rule.balancer
				break
			}
			if target == "" || (selected != "" && selected != target) {
				return ""
			}
			selected = target
		}
	}
	return selected
}

func (p *OutboundProfile) initSummary() {
	if p != nil && p.summary == nil {
		s := p.computeBalancerSummary()
		p.summary = &s
	}
}

// BalancerSummary describes the default pool, or all declared pools when
// the profile has no shared default. Count overlapping selectors only once.
func (p *OutboundProfile) BalancerSummary() (string, uint32) {
	if p == nil {
		return "", 0
	}
	if p.summary != nil {
		return p.summary.strategy, p.summary.members
	}
	s := p.computeBalancerSummary()
	return s.strategy, s.members
}

func (p *OutboundProfile) computeBalancerSummary() balancerSummary {
	var routing conf.RouterConfig
	if json.Unmarshal(p.Routing, &routing) != nil {
		return balancerSummary{}
	}
	var selectors []string
	var strategy string
	for _, pool := range routing.Balancers {
		if pool == nil || (p.DefaultBalancer != "" && pool.Tag != p.DefaultBalancer) {
			continue
		}
		selectors = append(selectors, pool.Selectors...)
		kind := pool.Strategy.Type
		if kind == "" {
			kind = "random"
		}
		if strategy == "" {
			strategy = kind
		} else if !strings.EqualFold(strategy, kind) {
			strategy = "mixed"
		}
	}

	var members uint32
	for _, raw := range p.Outbounds {
		var outbound struct {
			Tag string `json:"tag"`
		}
		if json.Unmarshal(raw, &outbound) != nil || outbound.Tag == "" {
			continue
		}
		for _, selector := range selectors {
			if strings.HasPrefix(outbound.Tag, selector) {
				members++
				break
			}
		}
	}
	return balancerSummary{strategy: strategy, members: members}
}

var xrayConfigFields = func() map[string]bool {
	fields := map[string]bool{}
	schema := reflect.TypeFor[conf.Config]()
	for i := 0; i < schema.NumField(); i++ {
		field := schema.Field(i)
		if !field.IsExported() {
			continue
		}
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		fields[strings.ToLower(name)] = true
	}
	return fields
}()
