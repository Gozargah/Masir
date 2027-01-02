// Package stockxray turns the config masir gives its own Xray into one that the Xray
// everybody can download runs, with the same decisions as far as that Xray can make them.
//
// masir's Xray is patched and wrapped by the daemon, so the daemon's config has parts only
// masir reads, and leaves out what the daemon does itself. docs/xray-config.md lists both.
//
// It works on the JSON the daemon answers GetXrayConfig with, on the client's side, so that
// it works with an older service too. Everything it needs is in that JSON.
package stockxray

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/route"
)

// Config is an exported config and what the person has to know about it.
type Config struct {
	JSON  []byte
	Notes []string // what it can't do, or needs, one sentence each
}

// Machine is what the tunnel's part of a config depends on.
type Machine struct {
	OS       string // as runtime.GOOS
	Resolved bool   // systemd-resolved answers the system's lookups, which Xray can then take over
}

type obj = map[string]any

const (
	fallbackBalancer = "masir-fallback"
	selectedRule     = "masir-selected" // for the daemon's own connections
	scopesKey        = "masirProfileRoutes"
	observersKey     = "masirObservers"
	block            = "block"
)

type exporter struct {
	top       obj
	machine   Machine
	inbounds  []obj
	outbounds []obj
	rules     []obj // the rules every connection meets
	notes     []string

	// What the providers' route tables became, see scopes.go.
	scopes     map[string]*scope
	scopeRules []obj
	balancers  []obj
	loopbacks  []obj
	entered    map[string]bool
	sent       map[string]target
	resolving  bool   // some provider's rules look at a name's addresses
	unmatched  string // the outbound of what no rule matches
}

// Export translates the daemon's config.
func Export(raw []byte, m Machine) (Config, error) {
	e := &exporter{machine: m, scopes: map[string]*scope{}, entered: map[string]bool{}, sent: map[string]target{}}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&e.top); err != nil {
		return Config{}, fmt.Errorf("read the daemon's config: %w", err)
	}
	for key := range e.top {
		if strings.HasPrefix(strings.ToLower(key), "masir") && key != scopesKey && key != observersKey {
			// Left out without a word, the config would do something else than masir does.
			return Config{}, fmt.Errorf("the daemon is newer than this masir: its config has %q, which this version can't translate", key)
		}
	}
	e.inbounds, e.outbounds = objects(e.top["inbounds"]), objects(e.top["outbounds"])
	routing, _ := e.top["routing"].(obj)
	if routing == nil {
		routing = obj{}
	}

	if log, ok := e.top["log"].(obj); ok {
		delete(log, "error") // masir's own log file
	}
	e.takeRules(routing)
	if err := e.readScopes(); err != nil {
		return Config{}, err
	}
	if err := e.takeScopes(); err != nil {
		return Config{}, err
	}
	e.takeObservers()
	e.takeTunnel()
	for _, o := range e.outbounds {
		e.flattenAccount(o)
	}
	outbounds := append(e.outbounds, e.loopbacks...)
	if i := slices.IndexFunc(outbounds, func(o obj) bool { return o["tag"] == e.unmatched }); i > 0 {
		// Xray sends what no rule matches through the first outbound.
		outbounds = slices.Concat(outbounds[i:i+1], outbounds[:i], outbounds[i+1:])
	}

	if e.resolving {
		routing["domainStrategy"] = "IPIfNonMatch"
	}
	routing["rules"] = append(e.scopeRules, e.rules...)
	if delete(routing, "balancers"); len(e.balancers) > 0 {
		routing["balancers"] = e.balancers
	}
	e.top["routing"] = routing
	e.top["inbounds"], e.top["outbounds"] = append([]obj{}, e.inbounds...), outbounds
	e.rename()
	e.describe()

	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(e.top); err != nil {
		return Config{}, err
	}
	return Config{JSON: bytes.TrimRight(out.Bytes(), "\n"), Notes: e.notes}, nil
}

func (e *exporter) note(format string, args ...any) {
	if n := fmt.Sprintf(format, args...); !slices.Contains(e.notes, n) {
		e.notes = append(e.notes, n)
	}
}

// takeRules reads the ordinary rules. The balancer for the routing mode exists so that the
// daemon can turn it without a restart; here the last rule names the outbound itself. The
// rule for the daemon's own connections has no use without the daemon.
func (e *exporter) takeRules(routing obj) {
	fallback := "direct"
	for _, b := range objects(routing["balancers"]) {
		if b["tag"] != fallbackBalancer {
			e.balancers = append(e.balancers, b)
		} else if s := list(b["selector"]); len(s) > 0 {
			fallback = s[0]
		}
	}
	for _, r := range objects(routing["rules"]) {
		if r["ruleTag"] == selectedRule {
			continue
		}
		if r["balancerTag"] == fallbackBalancer {
			target{outbound: fallback}.set(r)
		}
		e.rules = append(e.rules, r)
	}
}

// takeObservers leaves one observatory: Xray has room for one, where masir runs one for
// each provider. Every balancer compares only its own servers, so one that measures all of
// them serves all, if with one provider's settings.
func (e *exporter) takeObservers() {
	type observer struct {
		kind     string
		settings obj
	}
	var all []observer
	add := func(from obj) {
		for _, kind := range []string{"observatory", "burstObservatory"} {
			if s, ok := from[kind].(obj); ok && len(list(s["subjectSelector"])) > 0 {
				all = append(all, observer{kind, s})
			}
		}
	}
	add(e.top)
	for _, o := range objects(e.top[observersKey]) {
		add(o)
	}
	for _, key := range []string{observersKey, "observatory", "burstObservatory"} {
		delete(e.top, key)
	}
	if len(all) == 0 {
		for _, b := range e.balancers {
			// Xray refuses a fallback without an observatory. It is for when no server
			// answers, which nobody would notice.
			delete(b, "fallbackTag")
		}
		return
	}
	// The burst one measures everything the other does, and "leastLoad" needs it.
	best := all[max(0, slices.IndexFunc(all, func(o observer) bool { return o.kind == "burstObservatory" }))]
	var subjects []string
	differ := false
	for _, o := range all {
		for _, s := range list(o.settings["subjectSelector"]) {
			if !slices.Contains(subjects, s) {
				subjects = append(subjects, s)
			}
		}
		a, b := without(o.settings, "subjectSelector"), without(best.settings, "subjectSelector")
		differ = differ || o.kind != best.kind || !reflect.DeepEqual(a, b)
	}
	best.settings["subjectSelector"] = subjects
	e.top[best.kind] = best.settings
	if differ {
		e.note("Your providers measure their servers in different ways. Xray has room for one, so all are measured the same way, which can pick another server.")
	}
}

// takeTunnel writes the tunnel as Xray sets it up by itself: with the routes and, where it
// can, the system's DNS, which the daemon does for masir on some systems.
func (e *exporter) takeTunnel() {
	i := slices.IndexFunc(e.inbounds, func(in obj) bool {
		return in["tag"] == route.TunInbound && in["protocol"] == "tun"
	})
	if i < 0 {
		return
	}
	s, _ := e.inbounds[i]["settings"].(obj)
	if s == nil {
		return
	}
	// Names that masir chose for itself. Xray picks a free one.
	delete(s, "name")
	delete(s, "desc")
	ipv6 := false
	for _, gateway := range list(s["gateway"]) {
		prefix, err := netip.ParsePrefix(gateway)
		if err != nil {
			continue
		}
		if prefix.Addr().Is6() {
			ipv6 = true
		} else if next := prefix.Addr().Next(); prefix.Contains(next) {
			// masir names its own resolver here, which only the daemon runs. Lookups to any
			// address in the tunnel are answered by the "dns-out" outbound.
			s["dns"] = []string{next.String()}
		}
	}
	if e.machine.OS == "linux" {
		if len(list(s["autoSystemRoutingTable"])) == 0 {
			routes := []string{"0.0.0.0/0"}
			if ipv6 {
				routes = append(routes, "::/0")
			}
			s["autoSystemRoutingTable"] = routes
		}
		if e.machine.Resolved {
			s["autoSystemDnsToGateway"] = true
		}
	}
	// masir's tunnel refuses IPv6, as its DNS gives IPv4 addresses only.
	e.rules = slices.Insert(e.rules, 0, obj{
		"ruleTag": "tunnel-ipv6", "inboundTag": []string{route.TunInbound}, "ip": []string{"::/0"}, "outboundTag": block,
	})
}

// flattenAccount rewrites the one old form masir still keeps, a proxy whose user has no
// name: Xray drops that user. An HTTP proxy gets the same login as a header.
func (e *exporter) flattenAccount(o obj) {
	spell(o, "protocol", "settings")
	protocol := strings.ToLower(text(o["protocol"]))
	s, _ := o["settings"].(obj)
	if protocol != "http" && protocol != "socks" || s == nil {
		return
	}
	spell(s, "servers", "user", "pass", "level", "email", "headers")
	login := false
	if servers := objects(s["servers"]); len(servers) > 0 {
		for _, key := range []string{"user", "pass", "level", "email"} {
			delete(s, key)
		}
		server := servers[0]
		spell(server, "users")
		if users := objects(server["users"]); len(users) > 0 {
			login = true
			spell(users[0], "user", "pass", "level", "email")
			for key, value := range users[0] {
				s[key] = value
			}
		}
		for key, value := range server {
			if key != "users" {
				s[key] = value
			}
		}
	}
	delete(s, "servers")
	pass := text(s["pass"])
	if text(s["user"]) != "" || !login && pass == "" {
		return
	}
	if protocol == "socks" {
		e.note("The server %q has a login without a user name, which Xray can't send.", text(o["tag"]))
		return
	}
	headers, _ := s["headers"].(obj)
	if headers == nil {
		headers = obj{}
	}
	headers["Proxy-Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+pass))
	s["headers"] = headers
}

// tagFields hold names of inbounds, outbounds, rules and balancers.
var tagFields = []string{"tag", "ruleTag", "inboundTag", "outboundTag", "balancerTag", "selector", "fallbackTag", "subjectSelector", "dialerProxy"}

// rename gives what masir named for itself ordinary names.
func (e *exporter) rename() {
	// A rule's name is never mistaken for another thing's.
	type tag struct {
		rule bool
		name string
	}
	taken, names := map[tag]bool{}, map[tag]string{}
	visit(e.top, "", func(key, s string) string {
		if slices.Contains(tagFields, key) {
			taken[tag{key == "ruleTag", s}] = true
		}
		return s
	})
	visit(e.top, "", func(key, s string) string {
		if !slices.Contains(tagFields, key) {
			return s
		}
		plain, own := strings.CutPrefix(s, "masir-")
		if !own || e.scopeOf(s) != nil {
			return s
		}
		if s == route.ProxyInbound {
			plain = "proxy-in"
		}
		old := tag{key == "ruleTag", s}
		if names[old] == "" {
			fresh := tag{old.rule, plain}
			for n := 2; taken[fresh]; n++ {
				fresh.name = plain + "-" + strconv.Itoa(n)
			}
			taken[fresh], names[old] = true, fresh.name
		}
		return names[old]
	})
	// A provider's outbounds are named after ids and a digest. That name is long enough to
	// be nothing else wherever it is found, as in a balancer's weights.
	visit(e.top, "", func(_, s string) string {
		for _, scope := range e.scopes {
			s = strings.ReplaceAll(s, scope.prefix, scope.name+"/")
			s = strings.ReplaceAll(s, scope.quoted, scope.name+"/")
		}
		return s
	})
}

// describe says what the config itself can't.
func (e *exporter) describe() {
	if len(e.inbounds) == 0 {
		e.note("masir is off, so nothing can connect to this config. Turn masir on to get what it runs.")
		return
	}
	e.notes = append([]string{"Turn masir off before you run it: both would use the same ports."}, e.notes...)
	if slices.ContainsFunc(e.inbounds, func(in obj) bool { return in["tag"] == route.TunInbound }) {
		switch {
		case e.machine.OS == "windows":
			e.note("The tunnel needs an administrator, and wintun.dll beside xray.exe.")
		default:
			e.note("The tunnel needs root.")
		}
		if e.machine.OS == "darwin" || e.machine.OS == "linux" && !e.machine.Resolved {
			e.note("Xray can't set this system's DNS, as masir does. Set it to a public server such as 1.1.1.1 while the tunnel runs: lookups to your router go around the tunnel.")
		}
		if e.machine.OS == "linux" || e.machine.OS == "freebsd" {
			e.note("Connections that others open to this machine, such as SSH from another network, stop working while the tunnel runs. masir keeps them outside, and Xray can't.")
		}
		if e.machine.OS == "freebsd" {
			e.note("Rules for apps don't match: Xray can't find the app behind a connection on FreeBSD.")
		}
		e.note("Lookups other than addresses (TXT, MX, SRV) get an empty answer.")
	}
	geo := false
	visit(e.top, "", func(_, s string) string {
		geo = geo || strings.HasPrefix(s, "geoip:") || strings.HasPrefix(s, "geosite:")
		return s
	})
	if geo {
		e.note("Its geoip: and geosite: rules need masir's geoip.dat and geosite.dat, from Loyalsoldier/v2ray-rules-dat, beside xray.")
	}
}

// visit replaces every string in v, in place. key is the field that holds it, also for the
// strings of a list.
func visit(v any, key string, replace func(key, s string) string) any {
	switch node := v.(type) {
	case string:
		return replace(key, node)
	case obj:
		for k, child := range node {
			node[k] = visit(child, k, replace)
		}
	case []any:
		for i, child := range node {
			node[i] = visit(child, key, replace)
		}
	case []string:
		for i, child := range node {
			node[i] = replace(key, child)
		}
	case []obj:
		for _, child := range node {
			visit(child, key, replace)
		}
	}
	return v
}

func objects(v any) []obj {
	if all, ok := v.([]obj); ok {
		return all
	}
	var out []obj
	entries, _ := v.([]any)
	for _, entry := range entries {
		if o, ok := entry.(obj); ok {
			out = append(out, o)
		}
	}
	return out
}

// list reads a list of strings, which Xray also takes as one string with commas.
func list(v any) []string {
	switch v := v.(type) {
	case []string:
		return v
	case string:
		if v != "" {
			return strings.Split(v, ",")
		}
	case []any:
		var out []string
		for _, entry := range v {
			if s, ok := entry.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func text(v any) string { s, _ := v.(string); return s }

func without(o obj, key string) obj {
	out := obj{}
	for k, v := range o {
		if k != key {
			out[k] = v
		}
	}
	return out
}

// spell gives o's fields these names, where Xray takes them in any case. An exact one wins.
func spell(o obj, names ...string) {
	for key, value := range o {
		for _, name := range names {
			if key != name && strings.EqualFold(key, name) {
				if _, exact := o[name]; !exact {
					o[name] = value
				}
				delete(o, key)
			}
		}
	}
}
