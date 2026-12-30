package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Servers of the person's own: added from a share link or Xray JSON, kept in a local
// subscription that no provider refreshes. Every subscription's servers can be shared and
// copied; only these can be changed.

func serverCommands() *cobra.Command {
	add := leaf("add <link...>", "Add your own server from a share link, or from Xray JSON on stdin with -", cmdServerAdd, cobra.ArbitraryArgs,
		flagSpec{names: []string{"name"}, help: "a name, when adding one server"})
	add.Example = "# Add a server from its share link\n" +
		"masir server add 'vless://…#Home'\n" +
		"# Add servers from an Xray config\n" +
		"masir server add - < config.json"
	list := leaf("list", "List every server with its id", func(a args) error {
		a.flags["nodes"] = []string{"true"}
		return cmdSubList(a)
	}, cobra.NoArgs, flagSpec{names: []string{"json"}, bool: true, help: "one JSON object instead of the tree"})
	list.Aliases = []string{"ls"}
	share := leaf("share [id|name]", "Print a server's share link", cmdServerShare, cobra.MaximumNArgs(1))
	duplicate := leaf("copy [id|name]", "Copy a server into your own, where you can change it", cmdServerCopy, cobra.MaximumNArgs(1),
		flagSpec{names: []string{"name"}, help: "the copy's name"})
	rename := leaf("rename <id|name> <new-name>", "Rename one of your own servers", cmdServerRename, cobra.ExactArgs(2))
	edit := leaf("edit [id|name]", "Change one of your own servers as Xray JSON, in $EDITOR", cmdServerEdit, cobra.MaximumNArgs(1))
	remove := leaf("remove [id|name...]", "Remove your own servers", cmdServerRemove, cobra.ArbitraryArgs)
	remove.Aliases = []string{"rm"}
	share.ValidArgsFunction, duplicate.ValidArgsFunction = completeNodes, completeNodes
	rename.ValidArgsFunction, edit.ValidArgsFunction = completeOwnNode, completeOwnNode
	remove.ValidArgsFunction = completeOwnNodes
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

func cmdServerAdd(a args) error {
	text := strings.Join(a.pos, "\n")
	switch {
	case text == "-":
		b, err := io.ReadAll(io.LimitReader(os.Stdin, 10<<20))
		if err != nil {
			return err
		}
		text = string(b)
	case text == "" && ui.Interactive():
		var err error
		if text, err = ui.Text("Server link", "", func(v string) error {
			if !isServerLink(v) {
				return fail("enter a server's share link, like vless://…")
			}
			return nil
		}); err != nil {
			return err
		}
	case text == "":
		return advised("Pass a server's share link.", "See the usage:", "masir server add --help")
	}
	return addServers(text, a.str("name"))
}

// addServers saves the servers in text, and offers to use a single one.
func addServers(text, name string) error {
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.ImportLocalConfigsResponse, error) {
		return c.ImportLocalConfigs(ctx, &pb.ImportLocalConfigsRequest{Text: text, Name: name})
	})
	if status.Code(err) == codes.InvalidArgument {
		cliDiagnostic("Add a server", err)
		return &userError{headline: "masir can't use this server.",
			details: "Links that work start with vless://, vmess://, trojan://, ss://, socks:// or hysteria2://.\nXray JSON works too: masir server add - < config.json"}
	}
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
	s, cfg, err := chooseServer(a.arg(0), "Which server do you want to share?", false)
	if err != nil {
		return err
	}
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.GetConfigShareLinkResponse, error) {
		return c.GetConfigShareLink(ctx, &pb.GetConfigShareLinkRequest{SubscriptionId: s.sub.Id, ConfigId: cfg.Id})
	})
	if err != nil {
		return err
	}
	if ui.Styled() {
		ui.Info(fmt.Sprintf("Anyone with this link can use %q:", ui.Visual(cfg.Name)))
	}
	ui.Command(res.Link)
	return nil
}

func cmdServerCopy(a args) error {
	s, cfg, err := chooseServer(a.arg(0), "Which server do you want to copy?", false)
	if err != nil {
		return err
	}
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.DuplicateConfigResponse, error) {
		return c.DuplicateConfig(ctx, &pb.DuplicateConfigRequest{SubscriptionId: s.sub.Id, ConfigId: cfg.Id, Name: a.str("name")})
	})
	if err != nil {
		return err
	}
	ui.Success(fmt.Sprintf("Added %q [%s] to your servers.", ui.Visual(res.Config.Name), res.Config.Id))
	return nil
}

func cmdServerRename(a args) error {
	_, cfg, err := chooseServer(a.arg(0), "", true)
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
	if !interactiveFn() {
		return fail("masir server edit needs a terminal for the editor")
	}
	s, cfg, err := chooseServer(a.arg(0), "Which server do you want to change?", true)
	if err != nil {
		return err
	}
	cur, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.GetSubscriptionConfigJSONResponse, error) {
		return c.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: s.sub.Id, ConfigId: cfg.Id})
	})
	if err != nil {
		return err
	}
	return editText("masir-server-*.json", cur.Json, func(changed string) error {
		if strings.TrimSpace(changed) == strings.TrimSpace(cur.Json) {
			ui.Info("Unchanged.")
			return nil
		}
		_, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.AlterLocalConfigResponse, error) {
			return c.AlterLocalConfig(ctx, &pb.AlterLocalConfigRequest{ConfigId: cfg.Id, Json: &changed, ExpectedContentId: cfg.ContentId})
		})
		if status.Code(err) == codes.InvalidArgument {
			// Only the daemon's own words say what to correct in the text.
			return &userError{headline: "masir can't use this server.", details: hideAddresses(sentence(status.Convert(err).Message())), cause: err}
		}
		if err != nil {
			return err
		}
		ui.Success(fmt.Sprintf("Saved %q.", ui.Visual(cfg.Name)))
		return nil
	})
}

func cmdServerRemove(a args) error {
	all, err := loadNodes()
	if err != nil {
		return err
	}
	own := ownServers(all)
	var targets []*pb.SubscriptionConfig
	for _, q := range a.pos {
		_, cfg, err := resolveOwnNode(all, q)
		if err != nil {
			return err
		}
		if !slices.Contains(targets, cfg) {
			targets = append(targets, cfg)
		}
	}
	if len(targets) == 0 {
		if len(own) == 0 {
			ui.Info("You haven't added servers of your own.")
			return nil
		}
		if !ui.Interactive() {
			return fail("name the servers to remove: masir server remove <id|name...>")
		}
		opts := make([]ui.Option[*pb.SubscriptionConfig], len(own))
		for i, c := range own {
			opts[i] = ui.Option[*pb.SubscriptionConfig]{Label: c.Name, Hint: c.Protocol + " " + c.Id, Value: c}
		}
		if targets, err = ui.MultiSelect("Select servers to remove", opts, nil, true); err != nil {
			return err
		}
		ok, err := ui.Confirm(fmt.Sprintf("Remove %s? This can't be undone.", counted(len(targets), "server")), false)
		if err != nil || !ok {
			return err
		}
	}
	for _, cfg := range targets {
		if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.RemoveLocalConfigResponse, error) {
			return c.RemoveLocalConfig(ctx, &pb.RemoveLocalConfigRequest{ConfigId: cfg.Id})
		}); err != nil {
			return err
		}
		ui.Success(fmt.Sprintf("Removed %q.", ui.Visual(cfg.Name)))
	}
	return nil
}

func ownServers(all []subNodes) []*pb.SubscriptionConfig {
	var own []*pb.SubscriptionConfig
	for _, s := range ownSubs(all) {
		own = append(own, s.configs...)
	}
	return own
}

// mustBeOwn refuses to change a provider's server: the next refresh would undo it.
func mustBeOwn(s subNodes, cfg *pb.SubscriptionConfig) error {
	if s.sub.Local {
		return nil
	}
	return advised(fmt.Sprintf("%q comes from the subscription %q, which sets it again at every refresh.", ui.Visual(cfg.Name), ui.Visual(s.sub.Name)),
		"Make a copy of your own, and change that:", "masir server copy "+cfg.Id)
}

// chooseServer finds the server q names, or asks for one. own limits it to servers the
// person added.
func chooseServer(q, msg string, own bool) (subNodes, *pb.SubscriptionConfig, error) {
	all, err := loadNodes()
	if err != nil {
		return subNodes{}, nil, err
	}
	if q == "" {
		if own {
			all = ownSubs(all)
		}
		if !slices.ContainsFunc(all, func(s subNodes) bool { return len(s.configs) > 0 }) {
			return subNodes{}, nil, advised("You haven't added servers of your own.", "Add one from its share link:", "masir server add <link>")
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
	if own {
		return resolveOwnNode(all, q)
	}
	return resolveNode(all, q)
}

// serverMatch is a server and the subscription it is in.
type serverMatch struct {
	sub subNodes
	cfg *pb.SubscriptionConfig
}

// matchNodes finds the servers q can mean: the one with that id, else those with that whole
// name, else those with it in their name.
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
		return whole
	}
	return part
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
		lines = append(lines, fmt.Sprintf("%s  %s (%s)", nodeKey(m.sub.sub.Id, m.cfg.Id), m.cfg.Name, m.sub.sub.Name))
	}
	if more := len(found) - shown; more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", more))
	}
	return subNodes{}, nil, &userError{headline: fmt.Sprintf("%d servers match %q. Use the id of the one you mean:", len(found), ui.Visual(q)), details: strings.Join(lines, "\n")}
}

// resolveOwnNode is resolveNode for a command that changes a server: a provider's server
// with the same name isn't one it could mean.
func resolveOwnNode(all []subNodes, q string) (subNodes, *pb.SubscriptionConfig, error) {
	if own := ownSubs(all); len(matchNodes(own, q)) > 0 {
		return resolveNode(own, q)
	}
	s, cfg, err := resolveNode(all, q)
	if err != nil {
		return s, cfg, err
	}
	return s, cfg, mustBeOwn(s, cfg)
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
