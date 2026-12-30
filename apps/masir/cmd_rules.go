package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/route"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// ruleMatch is a rule's match part: an xray field rule without the outbound.
type ruleMatch map[string]any

type matcherKind struct{ key, label, hint string }

// The order the wizard offers them in, most used first.
var matcherKinds = []matcherKind{
	{"process", "Apps", "an app and all its helper processes"},
	{"domain", "Websites", "domains, sites and services"},
	{"ip", "IP addresses", "addresses, ranges and countries"},
	{"port", "Ports", "destination ports"},
	{"network", "Network", "TCP or UDP"},
	{"protocol", "Protocol", "http, tls, quic, bittorrent"},
	{"source", "Source IP", "which devices, when sharing over LAN"},
	{"sourcePort", "Source port", "the connecting side's port"},
}

// listKeys hold arrays in xray's rule format; the rest are strings.
var listKeys = map[string]bool{"domain": true, "ip": true, "protocol": true, "process": true, "source": true}

// orderedFlags lists matcher flags in deterministic application order, with
// "process" before "app" so --process and --app combine rather than overwrite.
var orderedFlags = []string{
	"domain", "ip", "port", "network", "protocol", "process", "app", "source", "source-port",
}

// flagKeys maps matcher flags to rule keys.
var flagKeys = map[string]string{
	"domain": "domain", "ip": "ip", "port": "port", "network": "network", "protocol": "protocol",
	"process": "process", "app": "process", "source": "source", "source-port": "sourcePort",
}

func parseMatch(raw string) (ruleMatch, error) {
	var m ruleMatch
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, fail("rule JSON: %v", err)
	}
	if m == nil {
		m = ruleMatch{}
	}
	return m, nil
}

func (m ruleMatch) values(key string) []string {
	switch v := m[key].(type) {
	case string:
		return splitList(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, x := range v {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return slices.Clone(v)
	case float64:
		return []string{fmt.Sprint(int(v))}
	}
	return nil
}

func (m ruleMatch) set(key string, vals []string) {
	if len(vals) == 0 {
		delete(m, key)
		return
	}
	if listKeys[key] {
		m[key] = vals
	} else {
		m[key] = strings.Join(vals, ",")
	}
}

func (m ruleMatch) json() string {
	b, _ := json.Marshal(m)
	return string(b)
}

func (m ruleMatch) clone() ruleMatch {
	out := make(ruleMatch, len(m))
	for k, v := range m {
		switch s := v.(type) {
		case []string:
			out[k] = slices.Clone(s)
		case []any:
			out[k] = slices.Clone(s)
		default:
			out[k] = v
		}
	}
	return out
}

// describe lists the matchers as tree rows, with friendly names.
func (m ruleMatch) describe() [][2]string {
	var rows [][2]string
	for _, k := range matcherKinds {
		vals := m.values(k.key)
		if len(vals) == 0 {
			continue
		}
		shown := make([]string, len(vals))
		for i, v := range vals {
			shown[i] = friendly(v)
		}
		if k.key == "network" || k.key == "port" || k.key == "sourcePort" {
			shown = []string{strings.Join(vals, ",")}
		}
		rows = append(rows, [2]string{k.label, strings.Join(shown, ", ")})
	}
	for k, v := range m { // anything the wizard doesn't know, shown as JSON
		if !slices.ContainsFunc(matcherKinds, func(mk matcherKind) bool { return mk.key == k }) {
			b, _ := json.Marshal(v)
			rows = append(rows, [2]string{k, string(b)})
		}
	}
	return rows
}

func (m ruleMatch) firstFriendly() string {
	for _, k := range matcherKinds {
		if vals := m.values(k.key); len(vals) > 0 {
			return ui.StripANSI(friendly(vals[0]))
		}
	}
	return "rule"
}

// matchFromFlags applies matcher flags to m: replacing each given key, or adding to it
// with appendMode.
func matchFromFlags(a args, m ruleMatch, appendMode bool) (bool, error) {
	changed := false
	for _, flag := range orderedFlags {
		key := flagKeys[flag]
		if !a.has(flag) {
			continue
		}
		vals := a.list(flag)
		if key == "process" && flag == "process" {
			vals = nil // process names may contain commas; take them whole
			for _, v := range a.flags[flag] {
				if v = strings.TrimSpace(v); v != "" {
					vals = append(vals, v)
				}
			}
		}
		if err := validateMatcher(key, vals); err != nil {
			return false, err
		}
		if appendMode || (key == "process" && flag == "app" && a.has("process")) {
			vals = dedupe(append(m.values(key), vals...))
		}
		m.set(key, vals)
		changed = true
	}
	return changed, nil
}

func validateMatcher(key string, vals []string) error {
	for _, v := range vals {
		var err error
		switch key {
		case "domain":
			err = validateDomain(v)
		case "ip", "source":
			err = validateIP(v)
		case "port", "sourcePort":
			err = validatePorts(v)
		case "network":
			if v != "tcp" && v != "udp" {
				err = fail("network is tcp or udp")
			}
		case "protocol":
			if !slices.Contains([]string{"http", "tls", "quic", "bittorrent"}, v) {
				err = fail("protocol is http, tls, quic or bittorrent")
			}
		}
		if err != nil {
			return fail("%s %q: %v", key, v, err)
		}
	}
	return nil
}

// pickMatch is the wizard's "what should this rule match" step, starting from m.
func pickMatch(m ruleMatch) (ruleMatch, error) {
	opts := make([]ui.Option[string], len(matcherKinds))
	var initial []string
	for i, k := range matcherKinds {
		opts[i] = ui.Option[string]{Label: k.label, Hint: k.hint, Value: k.key}
		if len(m.values(k.key)) > 0 {
			initial = append(initial, k.key)
		}
	}
	kinds, err := ui.MultiSelect("What should this rule match?", opts, initial, true)
	if err != nil {
		return nil, err
	}
	out := ruleMatch{}
	for k, v := range m { // keep keys the wizard doesn't handle
		if !slices.ContainsFunc(matcherKinds, func(mk matcherKind) bool { return mk.key == k }) {
			out[k] = v
		}
	}
	for _, k := range matcherKinds {
		if !slices.Contains(kinds, k.key) {
			continue
		}
		vals, err := pickMatcher(k.key, m.values(k.key))
		if err != nil {
			return nil, err
		}
		out.set(k.key, vals)
	}
	if len(out) == 0 {
		return nil, fail("a rule needs at least one thing to match")
	}
	return out, nil
}

func pickMatcher(key string, current []string) ([]string, error) {
	switch key {
	case "process":
		return pickApps(current)
	case "domain":
		return ui.NewPicker(ui.PickParams{
			Context: appCtx,
			Message: "Which websites?", Multi: true, Required: true, Initial: current,
			AddCustom: true, Validate: validateDomain,
			Groups: []ui.PickGroup{geoGroup("By country", siteCountries), geoGroup("Sites & services", siteServices)},
			More:   geoSource(pb.GeoKind_GEO_KIND_SITE),
		}).Run()
	case "ip":
		return ui.NewPicker(ui.PickParams{
			Context: appCtx,
			Message: "Which IP addresses?", Multi: true, Required: true, Initial: current,
			AddCustom: true, Validate: validateIP,
			Groups: []ui.PickGroup{geoGroup("By country", ipCountries), geoGroup("Other", ipOther)},
			More:   geoSource(pb.GeoKind_GEO_KIND_IP),
		}).Run()
	case "port", "sourcePort":
		label := "Ports (e.g. 443, 1000-2000)"
		if key == "sourcePort" {
			label = "Source ports (e.g. 5000-6000)"
		}
		v, err := ui.Text(label, strings.Join(current, ","), validatePorts)
		return splitList(v), err
	case "network":
		cur := strings.Join(current, ",")
		if cur == "" {
			cur = "tcp,udp"
		}
		v, err := ui.Select("Which network?", []ui.Option[string]{
			{Label: "TCP and UDP", Value: "tcp,udp"}, {Label: "TCP only", Value: "tcp"}, {Label: "UDP only", Value: "udp"},
		}, cur)
		return splitList(v), err
	case "protocol":
		return ui.MultiSelect("Which protocols? (detected from the traffic)", []ui.Option[string]{
			{Label: "http", Value: "http"}, {Label: "tls", Hint: "HTTPS and most encrypted traffic", Value: "tls"},
			{Label: "quic", Hint: "HTTP/3", Value: "quic"}, {Label: "bittorrent", Value: "bittorrent"},
		}, current, true)
	case "source":
		v, err := ui.Text("Source IPs or ranges (e.g. 192.168.1.20, 10.0.0.0/8)", strings.Join(current, ","), validateIPs)
		return splitList(v), err
	}
	return nil, fail("unknown matcher %q", key)
}

func pickApps(current []string) ([]string, error) {
	return ui.NewPicker(ui.PickParams{
		Context: appCtx,
		Message: "Pick an app", Multi: true, Required: true, Initial: current,
		AddCustom: true, Validate: func(v string) error {
			if strings.TrimSpace(v) == "" {
				return fail("enter a program name as the process runs it (case-sensitive) or a full path")
			}
			return nil
		},
		Groups: appGroups(),
	}).Run()
}

// pickTarget asks where matching traffic goes; current is a target string.
func pickTarget(all []subNodes, current string) (string, error) {
	opts := []ui.Option[string]{
		{Label: "proxy", Hint: "the active proxy", Value: "proxy"},
		{Label: "a specific proxy…", Hint: "pin to one config, from any subscription", Value: "pin"},
		{Label: "direct", Hint: "skip the proxy", Value: "direct"},
		{Label: "block", Hint: "drop the traffic", Value: "block"},
	}
	if res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.ListOutboundsResponse, error) {
		return c.ListOutbounds(ctx, &pb.ListOutboundsRequest{})
	}); err == nil {
		for _, o := range res.Outbounds {
			opts = append(opts, ui.Option[string]{Label: o.Tag, Hint: "custom outbound", Value: "outbound:" + o.Tag})
		}
	}
	initial := current
	if strings.HasPrefix(current, "config:") {
		initial = "pin"
	}
	choice, err := ui.Select("Where should matching traffic go?", opts, initial)
	if err != nil || choice != "pin" {
		return choice, err
	}
	if len(all) == 0 {
		return "", advised("There are no subscriptions to pin to.", "Add one:", "masir sub add <url>")
	}
	key, _, err := pickNode(all, "Pin the rule to which proxy?", strings.TrimPrefix(current, "config:"))
	if err != nil {
		return "", err
	}
	return "config:" + key, nil
}

// targetFromFlags reads -o/--outbound and --via: proxy, direct, block, outbound:<tag>,
// or a proxy, which pins the rule to that config. --via takes its id or name; -o only the id,
// so that a mistyped "proxy" can't pin the rule to a server with a name like it.
func targetFromFlags(a args, all []subNodes) (string, bool, error) {
	return targetFromFlagsLazy(a, func() ([]subNodes, error) { return all, nil })
}

func targetFromFlagsLazy(a args, getNodes func() ([]subNodes, error)) (string, bool, error) {
	v := a.str("outbound")
	if a.has("via") {
		v = a.str("via")
	}
	switch {
	case v == "":
		return "", false, nil
	case v == "proxy" || v == "direct" || v == "block" || strings.HasPrefix(v, "outbound:") || strings.HasPrefix(v, "config:"):
		return v, true, nil
	}
	all, err := getNodes()
	if err != nil {
		return "", false, err
	}
	if a.has("via") {
		s, cfg, err := resolveNode(all, v)
		if err != nil {
			return "", false, err
		}
		return "config:" + nodeKey(s.sub.Id, cfg.Id), true, nil
	}
	s, cfg, ok := findNode(all, v)
	if !ok {
		return "", false, advised(fmt.Sprintf("There is no proxy with id %q.", v), "See the list:", "masir server list")
	}
	return "config:" + nodeKey(s.sub.Id, cfg.Id), true, nil
}

// missingFromFlags reads --if-missing. Unspecified leaves the choice to the daemon: block
// for a new pin, unchanged for an existing one.
func missingFromFlags(a args, target string) (pb.MissingServer, error) {
	if !a.has("if-missing") {
		return pb.MissingServer_MISSING_SERVER_UNSPECIFIED, nil
	}
	if !strings.HasPrefix(target, "config:") {
		return 0, advised("--if-missing is for a rule pinned to one proxy.", "Pin it with:", "--via <proxy id>")
	}
	switch a.str("if-missing") {
	case "block":
		return pb.MissingServer_MISSING_SERVER_BLOCK, nil
	case "proxy":
		return pb.MissingServer_MISSING_SERVER_USE_SELECTED, nil
	}
	return 0, fail("--if-missing takes block or proxy")
}

// pickMissing asks what a pinned rule does once its proxy is gone.
func pickMissing(target string, current pb.MissingServer) (pb.MissingServer, error) {
	if !strings.HasPrefix(target, "config:") {
		return pb.MissingServer_MISSING_SERVER_UNSPECIFIED, nil
	}
	if current == pb.MissingServer_MISSING_SERVER_UNSPECIFIED {
		current = pb.MissingServer_MISSING_SERVER_BLOCK
	}
	return ui.Select("If that proxy disappears from its subscription?", []ui.Option[pb.MissingServer]{
		{Label: "block", Hint: "drop the traffic until you pick another", Value: pb.MissingServer_MISSING_SERVER_BLOCK},
		{Label: "use the active proxy", Hint: "keep working through another server", Value: pb.MissingServer_MISSING_SERVER_USE_SELECTED},
	}, current)
}

// missingText says what happens to a pinned rule once its proxy is gone.
func missingText(w pb.MissingServer) string {
	switch w {
	case pb.MissingServer_MISSING_SERVER_BLOCK:
		return "blocked if it disappears"
	case pb.MissingServer_MISSING_SERVER_USE_SELECTED:
		return "uses the active proxy if it disappears"
	}
	return ""
}

func cmdRulesAdd(a args) error {
	rules, err := listRules()
	if err != nil {
		return err
	}

	var cachedNodes []subNodes
	var loadedNodes bool
	getNodes := func() ([]subNodes, error) {
		if !loadedNodes {
			var nerr error
			cachedNodes, nerr = loadNodes()
			if nerr != nil {
				return nil, nerr
			}
			loadedNodes = true
		}
		return cachedNodes, nil
	}

	match := ruleMatch{}
	if a.has("json") {
		if match, err = parseMatch(a.str("json")); err != nil {
			return err
		}
	}
	fromFlags, err := matchFromFlags(a, match, true)
	if err != nil {
		return err
	}
	target, haveTarget, err := targetFromFlagsLazy(a, getNodes)
	if err != nil {
		return err
	}

	interactive := !fromFlags && !a.has("json")
	if interactive {
		if !ui.Interactive() {
			return advised("Without a terminal, a rule's matchers must be passed as flags.", "See them:", "masir rules add --help")
		}
		if match, err = pickMatch(match); err != nil {
			return err
		}
	}
	if len(match) == 0 {
		return fail("a rule needs at least one thing to match")
	}
	if !haveTarget {
		target = "proxy"
		if interactive {
			all, err := getNodes()
			if err != nil {
				return err
			}
			if target, err = pickTarget(all, "proxy"); err != nil {
				return err
			}
		}
	}
	missing, err := missingFromFlags(a, target)
	if err != nil {
		return err
	}
	if interactive && !a.has("if-missing") {
		if missing, err = pickMissing(target, missing); err != nil {
			return err
		}
	}
	var all []subNodes
	if strings.HasPrefix(target, "config:") {
		all, _ = getNodes()
	}

	name := a.str("name")
	if name == "" {
		name = uniqueName(slug(match.firstFriendly()+"-"+targetWord(target, all)), rules)
		if interactive {
			if name, err = ui.Text("Rule name", name, validateRuleName(rules, "")); err != nil {
				return err
			}
		}
	} else if err := validateRuleName(rules, "")(name); err != nil {
		return err
	}

	sp := ui.Spin("Checking the rule with xray")
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.AddRoutingResponse, error) {
		return c.AddRouting(ctx, &pb.AddRoutingRequest{RuleTag: name, RuleJson: match.json(), Target: target, WhenMissing: missing})
	}); err != nil {
		if cancelled(err) {
			return err
		}
		failWith(sp, "", err)
		return errReported
	}
	st, _ := currentStatus()
	note := "saved; applies when masir connects"
	if st != nil && st.XrayRunning {
		if st.Settings.GetRulesEnabled() {
			note = "applied to running xray"
		} else {
			note = "saved while rules are disabled"
		}
	}
	sp.Stop(ui.Visual(fmt.Sprintf("Rule %q %s %s added (%s)", name, ui.Dim("→"), targetText(target, "", false, all), note)))
	ui.Message(ui.Visual(ui.Tree(match.describe())))
	if healthyForStar(st) && st.Settings.GetRulesEnabled() {
		starWin(false)
	}
	return nil
}

func cmdRulesList(a args) error {
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.ListRoutingRulesResponse, error) {
		return c.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
	})
	if err != nil {
		return err
	}
	if a.boolean("json", false) {
		res.SupportsMovingRules = false // for clients, not about the rules
		fmt.Println(protojson.MarshalOptions{Multiline: true}.Format(res))
		return nil
	}
	st, err := currentStatus()
	if err != nil {
		return err
	}
	all := nodesIfPinned(res.Rules)
	problems := map[string]*pb.RuleProblem{}
	for _, p := range st.RuleProblems {
		problems[p.RuleTag] = p
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\n%s\n", ui.Bold(fmt.Sprintf("Rules (%d)", len(res.Rules))))
	if len(res.Rules) > 0 && !st.Settings.GetRulesEnabled() {
		b.WriteString(ui.Yellow("▲ All rules are off; `masir rules enable --all` turns them back on.") + "\n")
	}
	for i, r := range res.Rules {
		m, _ := parseMatch(r.RuleJson)
		name, target := ui.Bold(r.RuleTag), ruleTargetText(r, all)
		if r.Disabled {
			name, target = ui.Dim(r.RuleTag+" (off)"), ui.Dim(ui.StripANSI(target))
		}
		fmt.Fprintf(&b, "\n%s %s %s %s\n", ui.Dim(fmt.Sprintf("%d.", i+1)), name, ui.Dim("→"), target)
		if text := missingText(r.WhenMissing); text != "" && !r.FellBack {
			b.WriteString("   " + ui.Dim(text) + "\n")
		}
		if r.Disabled {
			reason := r.DisabledReason
			if reason == "" {
				reason = "turned off"
			}
			b.WriteString("   " + ui.Dim(reason+" — `masir rules enable "+quoteArg(r.RuleTag)+"` turns it back on") + "\n")
		}
		if p, ok := problems[r.RuleTag]; ok && !r.Disabled {
			note := "can't run: " + p.Message
			if p.Suspended {
				note += " (masir is running without it)"
			}
			b.WriteString("   " + ui.Red(note) + "\n")
		}
		if rows := m.describe(); len(rows) > 0 {
			b.WriteString(indent(ui.Tree(rows), "   ") + "\n")
		}
	}
	mode := "direct"
	if st.Settings.GetFallback() == pb.Fallback_FALLBACK_PROXY {
		mode = "proxy"
	}
	fmt.Fprintf(&b, "\n%s %s %s %s %s\n", ui.Dim(fmt.Sprintf("%d.", len(res.Rules)+1)), ui.Bold("default"), ui.Dim("→"),
		targetText(mode, "", false, nil), ui.Dim("(catch-all • change with `masir mode`)"))
	fmt.Fprintf(&b, "\n%s\n", ui.Dim("Top to bottom, the first match wins. DNS and LAN rules are built in."))
	fmt.Print(ui.Visual(b.String())) // rule and config names, in display order
	return nil
}

// How `rules remove` asks which rules, and whether it's sure; tests answer both themselves.
var (
	pickRulesToRemove  = ui.MultiSelect[string]
	confirmRemoveRules = ui.Confirm
)

func cmdRulesRemove(a args) error {
	rules, err := listRules()
	if err != nil {
		return err
	}
	names := dedupe(a.pos)
	if len(names) == 0 {
		if len(rules) == 0 {
			ui.Info("No rules to remove.")
			return nil
		}
		if !interactiveFn() {
			return fail("name the rules to remove: masir rules rm <name...>")
		}
		all := nodesIfPinned(rules)
		opts := make([]ui.Option[string], len(rules))
		for i, r := range rules {
			opts[i] = ui.Option[string]{Label: r.RuleTag, Hint: "→ " + ui.StripANSI(ruleTargetText(r, all)), Value: r.RuleTag}
		}
		if names, err = pickRulesToRemove("Select rules to remove", opts, nil, true); err != nil {
			return err
		}
		ok, err := confirmRemoveRules(fmt.Sprintf("Remove %s? This can't be undone.", counted(len(names), "rule")), false)
		if err != nil || !ok {
			return err
		}
	}
	for _, n := range names {
		if !slices.ContainsFunc(rules, func(r *pb.RoutingRule) bool { return r.RuleTag == n }) {
			return fail("no rule named %q", n)
		}
	}
	for _, n := range names {
		if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.RemoveRoutingResponse, error) {
			return c.RemoveRouting(ctx, &pb.RemoveRoutingRequest{RuleTag: n})
		}); err != nil {
			return err
		}
		ui.Success(ui.Visual(fmt.Sprintf("Removed rule %q.", n)))
	}
	return nil
}

func cmdRulesTest(a args) error {
	dest := a.arg(0)
	if dest == "" {
		return fail("usage: masir rules test <domain|ip> [--port 443] [--network tcp]")
	}
	port := uint32(443)
	if v := a.str("port"); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err != nil || n < 1 || n > 65535 {
			return fail("--port is 1-65535")
		}
		port = uint32(n)
	}
	network := a.str("network")
	if network == "" {
		network = "tcp"
	}
	asJSON := a.boolean("json", false)
	st, err := currentStatus()
	if err != nil {
		return err
	}
	// As the traffic of an app arrives: without TUN that is the proxy port, which uses the
	// selected proxy in either mode.
	req := &pb.TestRoutingRequest{Port: port, Network: network, InboundTag: route.Inbound(st)}
	kind := "domain"
	if ip := net.ParseIP(dest); ip != nil {
		req.Ip, kind = dest, "IP"
	} else {
		req.Domain = dest
	}
	ask := call[*pb.TestRoutingResponse]
	if asJSON {
		ask = callOnce[*pb.TestRoutingResponse] // it may open no prompt
	}
	res, err := ask(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.TestRoutingResponse, error) {
		return c.TestRouting(ctx, req)
	})
	if err != nil {
		if strings.Contains(err.Error(), "not running") {
			return advised("masir is off, and routes can only be tested while it runs.", "Turn it on:", "masir connect")
		}
		return err
	}
	place := 0 // of the rule that decided, as `masir rules` numbers them
	if res.MatchedUserRule && res.RuleTag != "" {
		rules, _ := listRules()
		place = 1 + slices.IndexFunc(rules, func(r *pb.RoutingRule) bool { return r.RuleTag == res.RuleTag })
	}
	if asJSON {
		b, err := marshalRoute(dest, req, res, place)
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	}
	var nodes []subNodes
	if _, _, _, ok := route.Server(res.OutboundTag); ok {
		nodes = loadNodesQuiet()
	}
	ui.Note(ui.Visual(strings.Join([]string{
		fmt.Sprintf("%s  %s", ui.Dim("Destination"), net.JoinHostPort(dest, strconv.Itoa(int(port)))+" ("+network+")"),
		fmt.Sprintf("%s  %s", ui.Dim("Goes to    "), outboundText(res.OutboundTag, st, nodes)),
		fmt.Sprintf("%s  %s", ui.Dim("Decided by "), deciderText(res, st, place)),
	}, "\n")), "Route for "+kind)
	if res.MatchedUserRule && healthyForStar(st) {
		starWin(false)
	}
	return nil
}

// deciderText says which rule sent a destination where it goes.
func deciderText(res *pb.TestRoutingResponse, st *pb.Status, place int) string {
	none := "no rule matches"
	if st.GetRevision() != 0 && !st.GetSettings().GetRulesEnabled() { // older daemons can't turn them off
		none = "rules are off"
	}
	switch route.DecidedBy(res) {
	case route.UserRule:
		number := ""
		if place > 0 {
			number = fmt.Sprintf("#%d ", place)
		}
		return "rule " + number + ui.Bold(strconv.Quote(res.RuleTag))
	case route.ByMode:
		return ui.Bold("default") + ui.Dim(" ("+none+" • change with `masir mode`)")
	case route.ByProxy:
		return ui.Bold("default") + ui.Dim(" ("+none+"; the proxy port uses the selected proxy in either mode)")
	case route.BuiltIn:
		why := route.Reason(res.RuleTag)
		if why == "" {
			why = res.RuleTag
		}
		return "a built-in route" + ui.Dim(" ("+why+")")
	case route.Undecided:
		return ui.Bold("default") + ui.Dim(" ("+none+")")
	}
	if res.MatchedUserRule { // the daemon doesn't say more
		return "one of your rules" + ui.Dim(" (`masir update` brings a daemon that names it)")
	}
	return "none of your rules"
}

// marshalRoute renders `rules test --json`. Rule is the person's rule by name, or the name
// Masir gives its own; ruleNumber is only there for the person's.
func marshalRoute(dest string, req *pb.TestRoutingRequest, res *pb.TestRoutingResponse, place int) ([]byte, error) {
	by := map[route.Decider]string{route.UserRule: "rule", route.ByMode: "default", route.ByProxy: "default",
		route.Undecided: "default", route.BuiltIn: "builtin"}[route.DecidedBy(res)]
	switch {
	case by == "" && res.MatchedUserRule:
		by = "rule" // of an older daemon, unnamed
	case by == "":
		by = "unknown"
	}
	return json.MarshalIndent(struct {
		Destination string `json:"destination"`
		Port        uint32 `json:"port"`
		Network     string `json:"network"`
		Outbound    string `json:"outbound"`
		DecidedBy   string `json:"decidedBy"` // rule, default, builtin or unknown
		Rule        string `json:"rule,omitempty"`
		RuleNumber  int    `json:"ruleNumber,omitempty"`
	}{dest, req.Port, req.Network, res.OutboundTag, by, res.RuleTag, place}, "", "  ")
}

func listRules() ([]*pb.RoutingRule, error) {
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.ListRoutingRulesResponse, error) {
		return c.ListRoutingRules(ctx, &pb.ListRoutingRulesRequest{})
	})
	if err != nil {
		return nil, err
	}
	return res.Rules, nil
}

// nodesIfPinned loads subscriptions only when a rule pins a config, to name it.
func nodesIfPinned(rules []*pb.RoutingRule) []subNodes {
	for _, r := range rules {
		if strings.HasPrefix(r.Target, "config:") {
			return loadNodesQuiet()
		}
	}
	return nil
}

func loadNodesQuiet() []subNodes {
	all, _ := loadNodes()
	return all
}

// ruleTargetText is targetText for a saved rule, naming a pinned proxy that is gone.
func ruleTargetText(r *pb.RoutingRule, all []subNodes) string {
	text := targetText(r.Target, r.ResolvedOutboundTag, r.FellBack, all)
	if id := strings.TrimPrefix(r.Target, "config:"); r.FellBack && id != r.Target && r.TargetName != "" {
		text = strings.Replace(text, id, r.TargetName, 1)
	}
	return text
}

// targetText colors a rule's target: block red, direct green, proxy cyan, pinned
// configs by name, and a fallen-back pin in yellow.
func targetText(target, resolved string, fellBack bool, all []subNodes) string {
	switch {
	case target == "block":
		return ui.Red("block")
	case target == "direct":
		return ui.Green("direct")
	case target == "proxy":
		if fellBack {
			return ui.Cyan("proxy") + ui.Yellow(" (none selected, goes direct)")
		}
		return ui.Cyan("proxy")
	case strings.HasPrefix(target, "outbound:"):
		return ui.Magenta(strings.TrimPrefix(target, "outbound:"))
	case strings.HasPrefix(target, "config:"):
		name := strings.TrimPrefix(target, "config:")
		if _, cfg, ok := findNode(all, name); ok {
			name = cfg.Name
		}
		if fellBack {
			to := ui.Cyan(resolved)
			if resolved == "block" {
				to = ui.Red("blocked")
			}
			return ui.Yellow(name+" unavailable") + ui.Dim(" → ") + to
		}
		return ui.Cyan(name) + ui.Dim(" (pinned)")
	}
	return target
}

// outboundText names an outbound tag from the running config for people.
func outboundText(tag string, st *pb.Status, all []subNodes) string {
	switch {
	case tag == "proxy":
		if st != nil && st.ActiveConfigName != "" {
			return ui.Cyan("proxy") + ui.Dim(" · "+st.ActiveConfigName)
		}
		return ui.Cyan("proxy")
	case tag == "masir-exit":
		name := "proxy"
		if st != nil && st.ActiveConfigName != "" {
			name = st.ActiveConfigName
		}
		return ui.Cyan(name) + ui.Dim(" → ") + ui.Cyan("WARP")
	case tag == "direct":
		return ui.Green("direct")
	case tag == "block":
		return ui.Red("block")
	case tag == "dns-out":
		return "DNS (answered by masir)"
	}
	sub, cfg, member, ok := route.Server(tag)
	if !ok {
		return ui.Magenta(tag)
	}
	own := "" // the outbound a server with routes of its own picked
	if member != "" {
		own = ui.Dim(", whose own routes pick " + member)
	}
	if strings.HasPrefix(tag, "masir-profile/"+sub+"/"+cfg+"/active-") {
		return outboundText("proxy", st, nil) + own
	}
	if s, c, ok := findNode(all, nodeKey(sub, cfg)); ok {
		return ui.Cyan(c.Name) + ui.Dim(" (pinned, "+s.sub.Name+")") + own
	}
	return ui.Magenta(tag)
}

func targetWord(target string, all []subNodes) string {
	if strings.HasPrefix(target, "config:") {
		if _, cfg, ok := findNode(all, strings.TrimPrefix(target, "config:")); ok {
			return cfg.Name
		}
		return "pinned"
	}
	return strings.TrimPrefix(target, "outbound:")
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = nonSlug.ReplaceAllString(strings.ToLower(ui.StripANSI(s)), "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	if s == "" || strings.HasPrefix(s, "masir-") {
		s = "rule-" + s
	}
	return strings.TrimSuffix(s, "-")
}

func uniqueName(base string, rules []*pb.RoutingRule) string {
	taken := func(n string) bool {
		return slices.ContainsFunc(rules, func(r *pb.RoutingRule) bool { return r.RuleTag == n })
	}
	name := base
	for i := 2; taken(name); i++ {
		name = fmt.Sprintf("%s-%d", base, i)
	}
	return name
}

func validateRuleName(rules []*pb.RoutingRule, self string) func(string) error {
	return func(n string) error {
		switch {
		case strings.TrimSpace(n) == "":
			return fail("a rule needs a name")
		case strings.HasPrefix(n, "masir-"):
			return fail("names starting with masir- are reserved")
		case n != self && slices.ContainsFunc(rules, func(r *pb.RoutingRule) bool { return r.RuleTag == n }):
			return fail("a rule named %q already exists", n)
		}
		return nil
	}
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func dedupe(vals []string) []string {
	seen := make(map[string]bool, len(vals))
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
