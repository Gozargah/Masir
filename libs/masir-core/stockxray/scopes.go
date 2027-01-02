package stockxray

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/route"
)

// A server from a provider can come with route tables of its own. masir keeps each apart
// from the person's rules and asks it once one of them picked that server. In plain Xray
// the same is a "loopback" outbound: it sends a connection through the rules again under
// another inbound tag, and the provider's rules take only that tag.

// scope is one provider's route table.
type scope struct {
	name        string // of its outbounds in the exported config
	prefix      string // of its outbounds in the daemon's
	quoted      string // the same inside a regular expression
	rules       []obj
	balancers   map[string]obj
	tags        []string // its outbounds
	strategy    string
	first       string            // takes what its rules don't match
	firstServer string            // takes masir's own lookups where the rules say direct
	direct      map[string]bool   // outbounds that leave without a server
	loopbacks   map[string]string // outbounds that only go through the rules again, and as what
}

// visitor is who meets a provider's rules: a connection, one that a loopback of the
// provider's sent through them again, or masir's lookups.
type visitor struct {
	step string   // the loopback's inbound tag; empty for a new connection
	seen []string // the loopbacks it went through. masir ends a connection in a circle.
	dns  *upstream
}

// upstream is the DNS over HTTPS server, the destination of every lookup.
type upstream struct {
	isIP bool
	port int
}

type target struct{ outbound, balancer string }

func (t target) set(rule obj) {
	delete(rule, "outboundTag")
	delete(rule, "balancerTag")
	if t.balancer != "" {
		rule["balancerTag"] = t.balancer
	} else {
		rule["outboundTag"] = t.outbound
	}
}

func anyAddress() []string { return []string{"0.0.0.0/0", "::/0"} }

// A provider can't need this many; every loopback could lead to every other.
const maxSteps = 200

func (e *exporter) readScopes() error {
	raw, _ := e.top[scopesKey].(obj)
	delete(e.top, scopesKey)
	pinned := 0
	for _, r := range e.rules { // in the order the person's rules name them
		tag := text(r["outboundTag"])
		fields, ok := raw[tag].(obj)
		if !ok || e.scopes[tag] != nil {
			continue
		}
		s := &scope{
			prefix:   strings.TrimPrefix(tag, "masir-profile-route/"),
			strategy: strings.ToLower(text(fields["domainStrategy"])),
			first:    text(fields["firstOutbound"]), firstServer: text(fields["firstServer"]),
			direct: map[string]bool{}, loopbacks: map[string]string{}, balancers: map[string]obj{},
		}
		s.quoted = regexp.QuoteMeta(s.prefix)
		if strings.Contains(s.prefix, "/active-") {
			s.name = "selected"
		} else {
			pinned++
			s.name = "pinned-" + strconv.Itoa(pinned)
		}
		for slices.ContainsFunc(e.outbounds, func(o obj) bool { return strings.HasPrefix(text(o["tag"]), s.name+"/") }) {
			s.name += "-"
		}
		direct, _ := fields["direct"].(obj)
		for t, yes := range direct {
			s.direct[t] = yes == true
		}
		loopbacks, _ := fields["loopbacks"].(obj)
		for t, step := range loopbacks {
			s.loopbacks[t] = text(step)
		}
		for _, b := range objects(fields["balancers"]) {
			s.balancers[text(b["tag"])] = b
		}
		for _, rule := range objects(fields["rules"]) {
			s.rules = append(s.rules, plainRule(rule))
		}
		for _, o := range e.outbounds {
			if t := text(o["tag"]); strings.HasPrefix(t, s.prefix) {
				s.tags = append(s.tags, t)
			}
		}
		e.scopes[tag] = s
	}
	return nil
}

func (e *exporter) scopeOf(tag string) *scope {
	for _, s := range e.scopes {
		if strings.Contains(tag, s.prefix) {
			return s
		}
	}
	return nil
}

// takeScopes points the person's rules at the providers' and writes those down.
func (e *exporter) takeScopes() error {
	for _, r := range e.rules {
		s := e.scopes[text(r["outboundTag"])]
		if s == nil {
			continue
		}
		var v visitor
		if r["ruleTag"] == route.DNSUpstream {
			port, _ := strconv.Atoi(fmt.Sprint(r["port"]))
			v.dns = &upstream{isIP: len(list(r["ip"])) > 0, port: port}
		}
		t, err := e.send(s, v)
		if err != nil {
			return err
		}
		t.set(r)
	}
	// What was a loopback is one again where a balancer chooses it, and gone otherwise.
	e.outbounds = slices.DeleteFunc(e.outbounds, func(o obj) bool {
		s := e.scopeOf(text(o["tag"]))
		return s != nil && s.loopbacks[text(o["tag"])] != "" && o["protocol"] != "loopback"
	})
	if !e.resolving {
		return nil
	}
	// Xray looks up a name's address once no rule at all matches the name. So nothing else
	// may match what is at a provider's rules: the other rules name the inbounds they are for.
	ingress := e.ingress()
	for _, r := range e.rules {
		if len(list(r["inboundTag"])) == 0 {
			r["inboundTag"] = slices.Clone(ingress)
		}
	}
	return nil
}

// ingress lists the tags connections arrive with, other than from a loopback.
func (e *exporter) ingress() []string {
	var tags []string
	add := func(v any) {
		if t := text(v); t != "" && !slices.Contains(tags, t) {
			tags = append(tags, t)
		}
	}
	for _, in := range e.inbounds {
		add(in["tag"])
	}
	if dns, ok := e.top["dns"].(obj); ok {
		add(dns["tag"])
		for _, server := range objects(dns["servers"]) {
			add(server["tag"])
		}
	}
	for _, o := range e.outbounds {
		if s, ok := o["settings"].(obj); ok {
			if reverse, ok := s["reverse"].(obj); ok {
				add(reverse["tag"])
			}
		}
	}
	return tags
}

// send is where v goes: through a loopback to the provider's rules, or straight to the
// server when they have only one answer.
func (e *exporter) send(s *scope, v visitor) (target, error) {
	tag := s.entry(v)
	if t, ok := e.sent[tag]; ok {
		return t, nil
	}
	rules, t, err := e.meet(s, v)
	if err != nil {
		return target{}, err
	}
	if len(rules) > 0 {
		if err := e.enter(s, v); err != nil {
			return target{}, err
		}
		e.loopbacks = append(e.loopbacks, loopback(tag, tag, rules))
		t = target{outbound: tag}
	}
	e.sent[tag] = t
	return t, nil
}

// entry is the inbound tag of the rules v meets. It is apart from the provider's own tags,
// or a balancer of theirs could choose the loopback of the same name.
func (s *scope) entry(v visitor) string {
	tag := "routes/" + s.name
	if v.dns != nil {
		tag += "/dns"
	}
	for _, step := range v.seen {
		tag += "/" + step
	}
	return tag
}

func loopback(tag, inbound string, rules []obj) obj {
	settings := obj{"inboundTag": inbound}
	if slices.ContainsFunc(rules, func(r obj) bool { return r["protocol"] != nil || r["attrs"] != nil }) {
		// A loopback forgets what was recognized in the connection. The name isn't among
		// that, so nothing else has to be found again.
		settings["sniffing"] = obj{"enabled": true, "destOverride": []string{}, "routeOnly": true}
	}
	return obj{"tag": tag, "protocol": "loopback", "settings": settings}
}

// enter writes the rules v meets down, once.
func (e *exporter) enter(s *scope, v visitor) error {
	tag := s.entry(v)
	if e.entered[tag] {
		return nil
	}
	e.entered[tag] = true
	if len(e.entered) > maxSteps {
		return fmt.Errorf("a provider's routes have too many steps to write down")
	}
	rules, end, err := e.meet(s, v)
	if err != nil {
		return err
	}
	resolves := v.step == "" && v.dns == nil && slices.ContainsFunc(rules, func(r obj) bool { return r["ip"] != nil })
	last := obj{"ruleTag": tag + "/default"}
	end.set(last)
	switch {
	case resolves && s.strategy == "ipondemand":
		// The address is looked up at the first rule that asks for one. Each rule from there
		// on waits for it, so that none matches the name before its turn.
		waits := false
		for _, r := range rules {
			waits = waits || r["ip"] != nil
			if waits && r["ip"] == nil {
				r["ip"] = anyAddress()
			}
		}
		last["ip"] = anyAddress()
		e.resolving = true
	case resolves && s.strategy == "ipifnonmatch" && !s.closed(v):
		// The last rule matches only once the address is known. Without one a connection to
		// an address that had a name is looked up again too, as in masir, but there is only
		// one outbound that needs no rule.
		last["ip"] = anyAddress()
		if e.unmatched == "" && end.outbound != "" {
			last = nil
		}
		e.resolving = true
	default:
		last["network"] = "tcp,udp"
	}
	if e.resolving && e.unmatched == "" {
		// Also for a name that has no address.
		e.unmatched = end.outbound
		if end.outbound == "" {
			e.unmatched = s.server()
		}
	}
	if last != nil {
		rules = append(rules, last)
	}
	for _, r := range rules {
		r["inboundTag"] = []string{tag}
		if t := text(r["ruleTag"]); t != "" && t != tag+"/default" {
			r["ruleTag"] = tag + "/" + t
		}
	}
	e.scopeRules = append(e.scopeRules, rules...)
	return nil
}

// closed reports whether one of the provider's rules takes everything that is left.
func (s *scope) closed(v visitor) bool {
	return slices.ContainsFunc(s.rules, func(r obj) bool { r, ok := s.applies(r, v); return ok && !conditional(r) })
}

// meet returns the rules v can match, in order, and where it goes when none does.
func (e *exporter) meet(s *scope, v visitor) ([]obj, target, error) {
	var rules []obj
	for _, r := range s.rules {
		r, ok := s.applies(r, v)
		if !ok {
			continue
		}
		t, err := e.target(s, v, r)
		if err != nil {
			return nil, target{}, err
		}
		if !conditional(r) {
			return rules, t, nil
		}
		t.set(r)
		rules = append(rules, r)
	}
	if s.first == "" {
		return rules, target{outbound: block}, nil
	}
	end, err := e.follow(s, v, s.first)
	return rules, end, err
}

// applies returns a copy of a rule as v meets it, without the conditions v always fulfills.
func (s *scope) applies(r obj, v visitor) (obj, bool) {
	ingress := s.prefix + "client"
	if v.step != "" {
		ingress = s.prefix + "step/" + v.step
	}
	if tags := list(r["inboundTag"]); len(tags) > 0 && !slices.Contains(tags, ingress) {
		return nil, false
	}
	r = without(r, "inboundTag")
	if v.dns == nil {
		return r, true
	}
	// A lookup is always the same: one destination, no app, and nothing looks up its name.
	// Few of a provider's rules are left for it.
	for key, value := range r {
		ok := true
		switch key {
		case "domain", "domains":
			ok = !v.dns.isIP
		case "ip":
			ok = v.dns.isIP
		case "port":
			ok = hasPort(value, v.dns.port)
			delete(r, key)
		case "network":
			ok = slices.Contains(networks(value), "tcp")
			delete(r, key)
		case "protocol":
			ok = slices.ContainsFunc(list(value), func(p string) bool { return p != "" && strings.HasPrefix("https", p) })
			delete(r, key)
		case "localOS", "ruleTag", "outboundTag", "balancerTag":
		default:
			ok = !slices.Contains(conditions, key)
		}
		if !ok {
			return nil, false
		}
	}
	return r, true
}

func (e *exporter) target(s *scope, v visitor, r obj) (target, error) {
	tag := text(r["balancerTag"])
	if out := text(r["outboundTag"]); out != "" || tag == "" { // as in Xray, the outbound wins
		return e.follow(s, v, out)
	}
	b := s.balancers[tag]
	if b == nil {
		return target{outbound: block}, nil
	}
	fallback := text(b["fallbackTag"])
	var members []string
	for _, t := range s.tags {
		if t == fallback || slices.ContainsFunc(list(b["selector"]), func(p string) bool { return strings.HasPrefix(t, p) }) {
			members = append(members, t)
		}
	}
	for _, m := range members {
		step := s.loopbacks[m]
		if step == "" {
			continue
		}
		if v.step != "" {
			// It can't be told here whether the balancer closes a circle.
			e.note("A provider balances between routes inside its routes. Xray could run in circles there, so the config blocks that part.")
			return target{outbound: block}, nil
		}
		next := visitor{step: step, seen: []string{step}, dns: v.dns}
		if err := e.enter(s, next); err != nil {
			return target{}, err
		}
		rules, _, err := e.meet(s, next)
		if err != nil {
			return target{}, err
		}
		i := slices.IndexFunc(e.outbounds, func(o obj) bool { return o["tag"] == m })
		e.outbounds[i] = loopback(m, s.entry(next), rules)
	}
	if v.dns != nil {
		if slices.ContainsFunc(members, func(m string) bool { return m != fallback && s.direct[m] }) {
			return target{outbound: s.server()}, nil
		}
		if s.direct[fallback] {
			b = without(b, "")
			tag += "/dns"
			b["tag"], b["fallbackTag"] = tag, s.server()
		}
	}
	if !slices.ContainsFunc(e.balancers, func(have obj) bool { return have["tag"] == tag }) {
		e.balancers = append(e.balancers, b)
	}
	return target{balancer: tag}, nil
}

func (e *exporter) follow(s *scope, v visitor, outbound string) (target, error) {
	if step := s.loopbacks[outbound]; step != "" {
		if slices.Contains(v.seen, step) {
			return target{outbound: block}, nil
		}
		return e.send(s, visitor{step: step, seen: append(slices.Clone(v.seen), step), dns: v.dns})
	}
	if v.dns != nil && s.direct[outbound] {
		return target{outbound: s.server()}, nil // a direct lookup shows the person's address
	}
	return target{outbound: outbound}, nil
}

func (s *scope) server() string {
	if s.firstServer == "" {
		return block
	}
	return s.firstServer
}

// conditions are the fields of a rule that narrow what it matches, but for "network" and
// "inboundTag".
var conditions = []string{"domain", "domains", "ip", "port", "sourceIP", "source", "sourcePort", "user", "vlessRoute",
	"protocol", "attrs", "localIP", "localPort", "process", "localOS"}

func conditional(r obj) bool {
	if n := networks(r["network"]); len(n) > 0 && !(slices.Contains(n, "tcp") && slices.Contains(n, "udp")) {
		return true
	}
	return slices.ContainsFunc(conditions, func(key string) bool { return r[key] != nil })
}

func networks(v any) []string {
	var out []string
	for _, n := range list(v) {
		out = append(out, strings.ToLower(strings.TrimSpace(n)))
	}
	return out
}

// plainRule spells a rule's fields as Xray documents them, where it takes any case, and
// drops the ones that say nothing.
func plainRule(r obj) obj {
	out := obj{}
	for key, value := range r {
		name := key
		for _, known := range append([]string{"network", "inboundTag", "outboundTag", "balancerTag", "ruleTag"}, conditions...) {
			if strings.EqualFold(key, known) {
				name = known
			}
		}
		if _, exact := r[name]; exact && name != key {
			continue
		}
		empty := value == nil
		switch v := value.(type) {
		case string:
			empty = v == "" && name != "port" && name != "sourcePort" && name != "localPort"
		case []any:
			empty = len(v) == 0
		case obj:
			empty = len(v) == 0
		}
		if !empty {
			out[name] = value
		}
	}
	return out
}

// hasPort reads Xray's ways to write ports: 443, "443", "1-1024,8443".
func hasPort(v any, port int) bool {
	var ports string
	switch v := v.(type) {
	case json.Number:
		ports = v.String()
	case string:
		ports = v
	default:
		return true // leave it to Xray
	}
	for part := range strings.SplitSeq(ports, ",") {
		low, high, ranged := strings.Cut(strings.TrimSpace(part), "-")
		if !ranged {
			high = low
		}
		from, err := strconv.Atoi(strings.TrimSpace(low))
		to, err2 := strconv.Atoi(strings.TrimSpace(high))
		if err == nil && err2 == nil && from <= port && port <= to {
			return true
		}
	}
	return false
}
