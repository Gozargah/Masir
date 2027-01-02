package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Servers of the person's own: added from a share link or Xray JSON, kept in a local
// subscription that no provider refreshes. Every subscription's servers can be shared,
// copied and edited; only these can be renamed without their JSON. They can be removed, and so
// can an edit of a provider's server.

func serverCommands() *cobra.Command {
	jsonFlag := flagSpec{names: []string{"json"}, bool: true, help: "one JSON object instead of the confirmation line"}
	add := leaf("add <link...>", "Add your own servers from share links or Xray JSON, as arguments, in a file or on stdin with -", cmdServerAdd, cobra.ArbitraryArgs,
		flagSpec{names: []string{"file"}, help: "read share links or Xray JSON from this file"},
		flagSpec{names: []string{"name"}, help: "a name, when adding one server"},
		jsonFlag)
	add.Example = "# Add a server from its share link\n" +
		"masir server add 'vless://…#Home'\n" +
		"# Add servers from a file of share links or an Xray config\n" +
		"masir server add --file config.json\n" +
		"# The same from standard input, printing the new ids for a script\n" +
		"masir server add - --json < config.json"
	list := leaf("list", "List every server with its id", func(a args) error {
		a.flags["nodes"] = []string{"true"}
		return cmdSubList(a)
	}, cobra.NoArgs, flagSpec{names: []string{"json"}, bool: true, help: "one JSON object instead of the tree"})
	list.Aliases = []string{"ls"}
	share := leaf("share [id|name]", "Print a server's share link", cmdServerShare, cobra.MaximumNArgs(1),
		flagSpec{names: []string{"json"}, bool: true, help: "one JSON object with the link in it"})
	duplicate := leaf("copy [id|name]", "Copy a server into your own, where no provider changes it", cmdServerCopy, cobra.MaximumNArgs(1),
		flagSpec{names: []string{"name"}, help: "the copy's name"}, jsonFlag)
	rename := leaf("rename <id|name> <new-name>", "Rename one of your own servers", cmdServerRename, cobra.ExactArgs(2))
	edit := leaf("edit [id|name] [-]", "Change a server as Xray JSON, in $EDITOR, from a file or from stdin with -", cmdServerEdit, cobra.MaximumNArgs(2),
		flagSpec{names: []string{"file"}, help: "replace the server with the Xray JSON in this file"})
	edit.Example = "# Open the server in $EDITOR\n" +
		"masir server edit Home\n" +
		"# Replace it with the one server in a file, without a terminal\n" +
		"masir server edit Home --file server.json\n" +
		"# The same from standard input\n" +
		"masir server edit Home - < server.json"
	edit.Long = edit.Short + ".\n\nThe name in the JSON (an outbound's tag, or a full config's remarks) is the server's name. " +
		"Editing a subscription's server keeps your version beside the provider's, and no refresh changes yours. " +
		"`masir server remove` deletes it again."
	remove := leaf("remove [id|name...]", "Remove your own servers, and your edits of a subscription's", cmdServerRemove, cobra.ArbitraryArgs)
	remove.Aliases = []string{"rm"}
	share.ValidArgsFunction, duplicate.ValidArgsFunction, edit.ValidArgsFunction = completeNodes, completeNodes, completeNodes
	rename.ValidArgsFunction = completeOwnNode
	remove.ValidArgsFunction = completeRemovableNodes
	server := group("server", "Add, share and change single servers", add, list, share, duplicate, rename, edit, serverMoveCommand(), remove)
	server.Aliases = []string{"servers"}
	return server
}

// isServerLink reports whether s is a link to something other than a web address: a server's
// share link. The daemon knows which kinds work, and says why another one doesn't.
func isServerLink(s string) bool {
	scheme, _, ok := strings.Cut(strings.TrimSpace(s), "://")
	return ok && scheme != "" && !strings.EqualFold(scheme, "http") && !strings.EqualFold(scheme, "https")
}

// maxServerInput is how much a file or standard input may hold, as in the desktop app.
const maxServerInput = 10 << 20

// readServerInput reads share links or Xray JSON from a file, or from standard input when
// path is "-", so that credentials stay out of the shell's history and the process list.
func readServerInput(path string) (string, error) {
	f, from := os.Stdin, "standard input"
	if path != "-" {
		var err error
		if f, err = os.Open(path); err != nil {
			return "", fail("can't read the file: %v", err)
		}
		defer f.Close()
		from = "the file"
	}
	b, err := io.ReadAll(io.LimitReader(f, maxServerInput+1))
	switch {
	case err != nil:
		return "", fail("can't read %s: %v", from, err)
	case len(b) > maxServerInput:
		return "", fail("%s is larger than 10 MB", from)
	case !utf8.Valid(b):
		return "", fail("%s isn't UTF-8 text", from)
	case strings.TrimSpace(string(b)) == "":
		return "", fail("%s is empty", from)
	}
	return string(b), nil
}

// serverJSON is a server in the JSON output of the commands that add or share one. It
// lists its fields one by one so that a server's settings can't slip in.
type serverJSON struct {
	ID             string `json:"id"`
	SubscriptionID string `json:"subscriptionId"`
	Name           string `json:"name"`
	Protocol       string `json:"protocol"`
	Warning        string `json:"warning,omitempty"`
}

func toServerJSON(subID string, c *pb.SubscriptionConfig) serverJSON {
	return serverJSON{ID: c.GetId(), SubscriptionID: subID, Name: c.GetName(), Protocol: c.GetProtocol(), Warning: c.GetWarning()}
}

func printServerJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false) // keeps a link's & as it is
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// mustNameServer refuses --json without a server: the picker draws on stdout.
func mustNameServer(a args) error {
	if !a.boolean("json", false) || a.arg(0) != "" {
		return nil
	}
	return advised("With --json, pass a server's id or name.", "They are listed by:", "masir server list")
}

func cmdServerAdd(a args) error {
	text, asJSON := strings.Join(a.pos, "\n"), a.boolean("json", false)
	var err error
	switch {
	case a.has("file") && text != "":
		return fail("pass --file, or servers as arguments, not both")
	case a.has("file"):
		if text, err = readServerInput(a.str("file")); err != nil {
			return err
		}
	case text == "-":
		if text, err = readServerInput(text); err != nil {
			return err
		}
	case text == "" && ui.Interactive() && !asJSON:
		if text, err = ui.Text("Server link", "", func(v string) error {
			if !isServerLink(v) {
				return fail("enter a server's share link, like vless://…")
			}
			return nil
		}); err != nil {
			return err
		}
	case text == "":
		return advised("Pass a server's share link, or a file with --file.", "See the usage:", "masir server add --help")
	}
	if !asJSON {
		return addServers(text, a.str("name"))
	}
	res, err := importServers(text, a.str("name"), true)
	if err != nil {
		return err
	}
	added := make([]serverJSON, len(res.Configs))
	for i, c := range res.Configs {
		added[i] = toServerJSON(res.SubscriptionId, c)
	}
	return printServerJSON(struct {
		Servers []serverJSON `json:"servers"`
		Skipped uint32       `json:"skipped"`
	}{added, res.Skipped})
}

func importServers(text, name string, asJSON bool) (*pb.ImportLocalConfigsResponse, error) {
	rpcCall := call[*pb.ImportLocalConfigsResponse]
	if asJSON {
		rpcCall = callOnce[*pb.ImportLocalConfigsResponse]
	}
	res, err := rpcCall(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.ImportLocalConfigsResponse, error) {
		return c.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: text, Name: name})
	})
	if status.Code(err) == codes.InvalidArgument {
		cliDiagnostic("Add a server", err)
		return nil, &userError{headline: "masir can't use this server.",
			details: "Links that work start with vless://, vmess://, trojan://, ss://, socks:// or hysteria2://.\nXray JSON works too: masir server add --file config.json"}
	}
	return res, err
}

// addServers saves the servers in text, and offers to use a single one.
func addServers(text, name string) error {
	res, err := importServers(text, name, false)
	if err != nil {
		return err
	}
	for _, c := range res.Configs {
		ui.Success(fmt.Sprintf("Added %q [%s] to your servers.", ui.Visual(c.Name), c.Id))
		if c.Warning != "" {
			ui.Warn(c.Warning)
		}
	}
	if res.Skipped > 0 {
		ui.Warn(fmt.Sprintf("Skipped %s that masir can't use.", counted(int(res.Skipped), "server")))
	}
	if len(res.Configs) != 1 || !ui.Interactive() {
		return nil
	}
	yes, err := ui.Confirm("Use it now?", activeKey() == "")
	if err != nil || !yes {
		return err
	}
	only := []subNodes{{sub: &pb.Subscription{Id: res.SubscriptionId}, configs: res.Configs}}
	return selectNode(only, nodeKey(res.SubscriptionId, res.Configs[0].Id), "Active outbound switched to", "interactive", false)
}

func cmdServerShare(a args) error {
	if err := mustNameServer(a); err != nil {
		return err
	}
	asJSON := a.boolean("json", false)
	s, cfg, err := chooseServer(a.arg(0), "Which server do you want to share?", resolveNode)
	if err != nil {
		return err
	}
	rpcCall := call[*pb.GetConfigShareLinkResponse]
	if asJSON {
		rpcCall = callOnce[*pb.GetConfigShareLinkResponse]
	}
	res, err := rpcCall(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.GetConfigShareLinkResponse, error) {
		return c.GetConfigShareLink(ctx, &pb.GetConfigShareLinkRequest{SubscriptionId: s.sub.Id, ConfigId: cfg.Id})
	})
	if err != nil {
		return err
	}
	if asJSON {
		return printServerJSON(struct {
			serverJSON
			Link string `json:"link"`
		}{toServerJSON(s.sub.Id, cfg), res.Link})
	}
	if ui.Styled() {
		ui.Info(fmt.Sprintf("Anyone with this link can use %q:", ui.Visual(cfg.Name)))
	}
	ui.Command(res.Link)
	return nil
}

func cmdServerCopy(a args) error {
	if err := mustNameServer(a); err != nil {
		return err
	}
	asJSON := a.boolean("json", false)
	s, cfg, err := chooseServer(a.arg(0), "Which server do you want to copy?", resolveNode)
	if err != nil {
		return err
	}
	rpcCall := call[*pb.DuplicateConfigResponse]
	if asJSON {
		rpcCall = callOnce[*pb.DuplicateConfigResponse]
	}
	res, err := rpcCall(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.DuplicateConfigResponse, error) {
		return c.DuplicateConfig(ctx, &pb.DuplicateConfigRequest{SubscriptionId: s.sub.Id, ConfigId: cfg.Id, Name: a.str("name")})
	})
	if err != nil {
		return err
	}
	if asJSON {
		return printServerJSON(toServerJSON(res.SubscriptionId, res.Config))
	}
	ui.Success(fmt.Sprintf("Added %q [%s] to your servers.", ui.Visual(res.Config.Name), res.Config.Id))
	return nil
}

func cmdServerRename(a args) error {
	all, err := loadNodes()
	if err != nil {
		return err
	}
	_, cfg, err := resolveOwnNode(all, a.arg(0))
	if err != nil {
		return err
	}
	name := a.arg(1)
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.AlterLocalConfigResponse, error) {
		return c.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: cfg.Id, Name: &name})
	}); err != nil {
		return err
	}
	ui.Success(fmt.Sprintf("Renamed %q to %q.", ui.Visual(cfg.Name), ui.Visual(name)))
	return nil
}

func cmdServerEdit(a args) error {
	file, hasInput := a.str("file"), a.has("file")
	pos := a.pos
	if n := len(pos); n > 0 && pos[n-1] == "-" {
		if hasInput {
			return fail("pass --file or -, not both")
		}
		file, hasInput, pos = "-", true, pos[:n-1]
	}
	if len(pos) > 1 { // what follows the name may be a server: don't repeat it
		return advised("Too many arguments: the new JSON comes from a file, or from standard input with -.", "See the usage:", "masir server edit --help")
	}
	if !hasInput && !interactiveFn() {
		return advised("Without a terminal for the editor, pass the server's new JSON.", "From a file, or from standard input with -:",
			"masir server edit <id|name> --file server.json", "masir server edit <id|name> -")
	}
	// The server is looked up before its new JSON is read, so a change made meanwhile is
	// noticed.
	s, cfg, err := chooseServer(args{pos: pos}.arg(0), "Which server do you want to change?", resolveEditedNode)
	if err != nil {
		return err
	}
	if !s.sub.Local {
		if err := canEditProviders(); err != nil { // before anything is typed
			return err
		}
	}
	save := func(changed string, typed bool) error {
		saved, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SubscriptionConfig, error) {
			if s.sub.Local { // as a daemon from before AlterConfig can
				res, err := c.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: cfg.Id, Json: &changed, ExpectedContentId: cfg.ContentId})
				return res.GetConfig(), err
			}
			res, err := c.AlterConfig(ctx, &pb.AlterConfigRequest{SubscriptionId: s.sub.Id, ConfigId: cfg.Id, Json: changed, ExpectedContentId: cfg.ContentId})
			return res.GetConfig(), err
		})
		if err != nil {
			return editFailure(cfg, err, typed)
		}
		ui.Success(fmt.Sprintf("Saved %q.", ui.Visual(saved.GetName()))) // the JSON may rename it
		return nil
	}
	if hasInput {
		changed, err := readServerInput(file)
		if err != nil {
			return err
		}
		return save(changed, false)
	}
	cur, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.GetSubscriptionConfigJSONResponse, error) {
		return c.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: s.sub.Id, ConfigId: cfg.Id})
	})
	if err != nil {
		return err
	}
	// The editor opens again on a refusal, so the person can correct what they typed.
	return editText("masir-server-*.json", cur.Json, func(changed string) error {
		if strings.TrimSpace(changed) == strings.TrimSpace(cur.Json) {
			ui.Info("Unchanged.")
			return nil
		}
		return save(changed, true)
	})
}

// canEditProviders fails as a daemon without AlterConfig would.
func canEditProviders() error {
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.ListSubscriptionsResponse, error) {
		return c.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{})
	})
	if err == nil && !res.SupportsEditingConfigs {
		err = status.Error(codes.Unimplemented, "the daemon can't edit a subscription's servers")
	}
	return err
}

// editFailure says why the daemon refused a server's new JSON. typed means the person wrote
// it in the editor just now, which opens again for them to correct it.
func editFailure(cfg *pb.SubscriptionConfig, err error, typed bool) error {
	const kept = "The server is as it was."
	switch status.Code(err) {
	case codes.Aborted:
		return &userError{headline: fmt.Sprintf("%q was changed somewhere else in the meantime.", ui.Visual(cfg.Name)),
			advice: advice{"Start again from the current version:", []string{"masir server edit " + cfg.Id}}, note: kept, cause: err}
	case codes.InvalidArgument:
		if typed {
			// Only the daemon's own words say what to correct in the text.
			return &userError{headline: "masir can't use this server.", details: hideAddresses(sentence(status.Convert(err).Message())), cause: err}
		}
		cliDiagnostic("Edit a server", err)
		// Only the daemon's own words about the document's form are repeated. Other
		// reasons come from Xray, and may quote the server's settings.
		reason := strings.TrimSuffix(status.Convert(err).Message(), ": invalid argument")
		if !strings.HasPrefix(reason, "the JSON ") {
			reason = actionMessage(err, "")
		}
		return &userError{headline: "masir can't use this JSON.", details: sentence(reason), note: kept, cause: err}
	}
	return err
}

func cmdServerRemove(a args) error {
	all, err := loadNodes()
	if err != nil {
		return err
	}
	var targets []string // as nodeKey has them: an id can be in several subscriptions
	for _, q := range a.pos {
		s, cfg, err := resolveEditedNode(all, q)
		if err == nil && cfg.EditedFrom == "" {
			err = mustBeOwn(s, cfg)
		}
		if err != nil {
			return err
		}
		if key := nodeKey(s.sub.Id, cfg.Id); !slices.Contains(targets, key) {
			targets = append(targets, key)
		}
	}
	if len(targets) == 0 {
		var opts []ui.Option[string]
		for _, s := range removableSubs(all) {
			for _, c := range s.configs {
				hint := c.Protocol + " " + c.Id
				if !s.sub.Local {
					hint += " (" + editedText(c) + s.sub.Name + ")"
				}
				opts = append(opts, ui.Option[string]{Label: c.Name, Hint: hint, Value: nodeKey(s.sub.Id, c.Id)})
			}
		}
		if len(opts) == 0 {
			ui.Info("You haven't added servers of your own.")
			return nil
		}
		if !ui.Interactive() {
			return fail("name the servers to remove: masir server remove <id|name...>")
		}
		if targets, err = ui.MultiSelect("Select servers to remove", opts, nil, true); err != nil {
			return err
		}
		ok, err := ui.Confirm(fmt.Sprintf("Remove %s? This can't be undone.", counted(len(targets), "server")), false)
		if err != nil || !ok {
			return err
		}
	}
	for _, key := range targets {
		s, cfg, _ := findNode(all, key)
		if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (any, error) {
			if s.sub.Local { // as a daemon from before RemoveConfig can
				return c.RemoveLocalConfig(ctx, &pb.RemoveLocalConfigRequest{ConfigId: cfg.Id})
			}
			return c.RemoveConfig(ctx, &pb.RemoveConfigRequest{SubscriptionId: s.sub.Id, ConfigId: cfg.Id})
		}); err != nil {
			return err
		}
		what := fmt.Sprintf("Removed %q.", ui.Visual(cfg.Name))
		if cfg.EditedFrom != "" {
			what = fmt.Sprintf("Removed your edited %q.", ui.Visual(cfg.Name))
			if _, _, theirs := findNode(all, nodeKey(s.sub.Id, cfg.EditedFrom)); theirs {
				what += " The provider's version stays."
			}
		}
		ui.Success(what)
	}
	return nil
}

// mustBeOwn refuses to rename or remove a provider's server: the provider lists it again.
func mustBeOwn(s subNodes, cfg *pb.SubscriptionConfig) error {
	if s.sub.Local {
		return nil
	}
	if cfg.EditedFrom != "" {
		return advised(fmt.Sprintf("%q is your version of a server of the subscription %q. Its name is in its JSON.", ui.Visual(cfg.Name), ui.Visual(s.sub.Name)),
			"Change it there:", "masir server edit "+cfg.Id)
	}
	return advised(fmt.Sprintf("%q comes from the subscription %q, which lists it again at every refresh.", ui.Visual(cfg.Name), ui.Visual(s.sub.Name)),
		"Edit it, its name included, or make a copy of your own:", "masir server edit "+cfg.Id, "masir server copy "+cfg.Id)
}

// chooseServer finds the server q names, with resolve, or asks for one.
func chooseServer(q, msg string, resolve func([]subNodes, string) (subNodes, *pb.SubscriptionConfig, error)) (subNodes, *pb.SubscriptionConfig, error) {
	all, err := loadNodes()
	if err != nil {
		return subNodes{}, nil, err
	}
	if q == "" {
		if !slices.ContainsFunc(all, func(s subNodes) bool { return len(s.configs) > 0 }) {
			return subNodes{}, nil, advised("There are no servers yet.", "Add one from its share link, or a subscription:", "masir server add <link>", "masir sub add <url>")
		}
		if !ui.Interactive() {
			return subNodes{}, nil, advised("Without a terminal, pass a server's id or name.", "They are listed by:", "masir server list")
		}
		key, _, err := pickNode(all, msg, activeKey())
		if err != nil {
			return subNodes{}, nil, err
		}
		s, cfg, _ := findNode(all, key)
		return s, cfg, nil
	}
	return resolve(all, q)
}

// serverMatch is a server and the subscription it is in.
type serverMatch struct {
	sub subNodes
	cfg *pb.SubscriptionConfig
}

// matchNodes finds the servers q can mean: the one with that id, else those with that whole
// name, else those with it in their name. The person's edit of a server comes before the
// provider's version, which only its id means then.
func matchNodes(all []subNodes, q string) []serverMatch {
	if s, cfg, ok := findNode(all, q); ok {
		return []serverMatch{{s, cfg}}
	}
	if q = strings.ToLower(strings.TrimSpace(q)); q == "" {
		return nil
	}
	var whole, part []serverMatch
	for _, s := range all {
		for _, c := range s.configs {
			switch name := strings.ToLower(c.Name); {
			case name == q:
				whole = append(whole, serverMatch{s, c})
			case strings.Contains(name, q):
				part = append(part, serverMatch{s, c})
			}
		}
	}
	if len(whole) > 0 {
		return preferEdited(whole)
	}
	return preferEdited(part)
}

// preferEdited drops the provider's versions of the edited servers in found.
func preferEdited(found []serverMatch) []serverMatch {
	return slices.DeleteFunc(slices.Clone(found), func(m serverMatch) bool {
		return slices.ContainsFunc(found, func(e serverMatch) bool {
			return e.cfg.EditedFrom == m.cfg.Id && e.sub.sub.Id == m.sub.sub.Id
		})
	})
}

// resolveNode finds the one server q means, or says which ones it could be.
func resolveNode(all []subNodes, q string) (subNodes, *pb.SubscriptionConfig, error) {
	found := matchNodes(all, q)
	switch len(found) {
	case 1:
		return found[0].sub, found[0].cfg, nil
	case 0:
		return subNodes{}, nil, advised(fmt.Sprintf("No server has the id or name %q.", ui.Visual(hideAddresses(q))), "See them all:", "masir server list")
	}
	const shown = 8
	var lines []string
	for _, m := range found[:min(len(found), shown)] {
		lines = append(lines, fmt.Sprintf("%s  %s (%s)", nodeKey(m.sub.sub.Id, m.cfg.Id), m.cfg.Name, editedText(m.cfg)+m.sub.sub.Name))
	}
	if more := len(found) - shown; more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", more))
	}
	return subNodes{}, nil, &userError{headline: fmt.Sprintf("%d servers match %q. Use the id of the one you mean:", len(found), ui.Visual(q)), details: strings.Join(lines, "\n")}
}

// resolveEditedNode is resolveNode for a command that changes a server: one of the person's
// own comes before a provider's with the same name.
func resolveEditedNode(all []subNodes, q string) (subNodes, *pb.SubscriptionConfig, error) {
	if own := ownSubs(all); len(matchNodes(own, q)) > 0 {
		return resolveNode(own, q)
	}
	return resolveNode(all, q)
}

// resolveOwnNode is resolveEditedNode for a change that a provider's server can't have.
func resolveOwnNode(all []subNodes, q string) (subNodes, *pb.SubscriptionConfig, error) {
	s, cfg, err := resolveEditedNode(all, q)
	if err != nil {
		return s, cfg, err
	}
	return s, cfg, mustBeOwn(s, cfg)
}

// editedText marks the person's version of a provider's server, before the subscription's name.
func editedText(c *pb.SubscriptionConfig) string {
	if c.EditedFrom == "" {
		return ""
	}
	return "edited, "
}

// removableSubs has the servers that `server remove` takes: the person's own, and their
// versions of a provider's.
func removableSubs(all []subNodes) []subNodes {
	var out []subNodes
	for _, s := range all {
		if !s.sub.Local {
			s.configs = slices.DeleteFunc(slices.Clone(s.configs), func(c *pb.SubscriptionConfig) bool { return c.EditedFrom == "" })
		}
		out = append(out, s)
	}
	return out
}

func ownSubs(all []subNodes) []subNodes {
	return slices.DeleteFunc(slices.Clone(all), func(s subNodes) bool { return !s.sub.Local })
}

// confirmReopen asks whether to go back to the editor; tests answer it themselves.
var confirmReopen = ui.Confirm

// editText opens text in the person's editor and gives save what they wrote. When that
// can't be used, it says why and opens the same file again, so a typing mistake never costs
// the rest of the work. If they'd rather stop, the file stays and they are told where. The
// error is errReported when everything about it was said.
func editText(pattern, text string, save func(string) error) error {
	f, err := os.CreateTemp("", pattern) // only the person can read it: a server has secrets
	if err != nil {
		return err
	}
	path := f.Name()
	keep := false
	defer func() {
		if !keep {
			os.Remove(path)
		}
	}()
	_, err = f.WriteString(strings.TrimRight(text, "\n") + "\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	for {
		editErr := openEditor(path)
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		edited := string(raw)
		if err = editErr; err == nil {
			err = save(edited)
		}
		if err == nil {
			return nil
		}
		if strings.TrimSpace(edited) == strings.TrimSpace(text) {
			return err // nothing was typed: a wrong $EDITOR, say
		}
		if !cancelled(err) {
			cliDiagnostic("Edit in the editor", err)
			showError(err)
			err = errReported
			if interactiveFn() {
				again, cerr := confirmReopen("Open it again?", true)
				if cerr == nil && again {
					continue
				}
				if cerr != nil {
					err = cerr
				}
			}
		}
		keep = true
		_ = os.Chmod(path, 0o600) // an editor may have put a new file in its place
		ui.Info("What you typed is kept in this file. Delete it when you no longer need it:")
		ui.Command(path)
		return err
	}
}

func openEditor(path string) error {
	argv := append(editorCommand(runtime.GOOS), path)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		// In masir's words: Go's are "exit status 1" and "fork/exec ...: no such file".
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return &userError{headline: fmt.Sprintf("the editor %s ended with an error, so nothing was saved", argv[0]), cause: err}
		}
		return &userError{
			headline: fmt.Sprintf("couldn't start the editor %s", argv[0]),
			advice:   advice{text: "Set EDITOR to the editor you use."},
			cause:    err,
		}
	}
	return nil
}

// editorCommand is $VISUAL or $EDITOR with its arguments, or an editor that goos has.
func editorCommand(goos string) []string {
	for _, name := range []string{"VISUAL", "EDITOR"} {
		if argv := splitCommand(os.Getenv(name)); len(argv) > 0 && argv[0] != "" {
			return argv
		}
	}
	if goos == "windows" {
		return []string{"notepad"}
	}
	return []string{"vi"}
}

// splitCommand splits a command at its spaces, except inside quotes. A backslash is kept as
// it is: Windows paths are full of them.
func splitCommand(s string) []string {
	var argv []string
	var word strings.Builder
	inWord, quote := false, rune(0)
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case unicode.IsSpace(r):
			if inWord {
				argv = append(argv, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		argv = append(argv, word.String())
	}
	return argv
}
