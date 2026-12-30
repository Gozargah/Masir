package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/spf13/cobra"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	masird "github.com/Gozargah/Masir/libs/masir-daemon"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func setupCommands() []*cobra.Command {
	export := leaf("export", "Write the whole setup as one file, for `masir apply`", cmdExport, cobra.NoArgs,
		flagSpec{names: []string{"output", "o"}, help: "write to this file, readable only by you, instead of stdout"},
		flagSpec{names: []string{"redact"}, bool: true, help: "leave out what is secret: addresses of subscriptions, and servers"},
		flagSpec{names: []string{"all-settings"}, bool: true, help: "include the settings that are at their default"})
	export.Example = "# Save the setup to a file\n" +
		"masir export -o setup.json\n" +
		"# Copy it to another machine\n" +
		"masir export | ssh server masir apply -\n" +
		"# Show it in a bug report, without the secrets\n" +
		"masir export --redact"

	apply := leaf("apply <file>", "Make this machine's setup match a file from `masir export`", cmdApply, cobra.ExactArgs(1),
		flagSpec{names: []string{"dry-run"}, bool: true, help: "show what would change, and change nothing"},
		flagSpec{names: []string{"prune"}, bool: true, help: "also remove what the file's sections don't have"},
		flagSpec{names: []string{"exit-code"}, bool: true, help: fmt.Sprintf("exit with %d when something changed, or would", exitSetupChanged)},
		flagSpec{names: []string{"json"}, bool: true, help: "one JSON object with the changes"})
	apply.Long = "Make this machine's subscriptions, servers, rules, settings and active server match a setup file.\n\n" +
		"The whole file is checked first, and nothing is changed if any of it is wrong. What is here but not in the file is left alone and listed, unless you pass --prune. " +
		"It never asks anything, and doesn't connect or disconnect: run `masir connect` for that.\n\n" +
		fmt.Sprintf("It exits with 0 when the setup is in place, %d when the file can't be applied, and %d when only a part of it could be.", exitInvalidSetup, exitSetupPartial)
	apply.Example = "# See what a file would change\n" +
		"masir apply setup.json --dry-run\n" +
		"# Apply it, then connect\n" +
		"masir apply setup.json && masir connect\n" +
		"# Read it from stdin, and remove everything it doesn't have\n" +
		"masir apply - --prune < setup.json"
	apply.ValidArgsFunction = completeSetupFile
	return []*cobra.Command{export, apply}
}

func cmdExport(a args) error {
	st, err := loadSetupState()
	if err != nil {
		return err
	}
	f, notes, err := exportSetup(st, a.boolean("all-settings", false))
	if err != nil {
		return err
	}
	hide := a.boolean("redact", false)
	if hide {
		f.redact(st.defaults.GetDohDns())
	}
	raw, err := f.marshal()
	if err != nil {
		return err
	}
	to := a.str("output")
	if a.has("output") && to == "" {
		return fail("--output needs a file name")
	}
	if to == "" || to == "-" {
		if _, err := os.Stdout.Write(raw); err != nil {
			return err
		}
	} else if err := writePrivateFile(to, raw); err != nil {
		return fail("can't write %s: %v", to, err)
	}
	// Never on stdout, where the document may be: not even in a terminal, to be copied whole.
	for _, note := range notes {
		fmt.Fprintln(os.Stderr, "warning: "+ui.Visual(note))
	}
	if !hide && f.hasSecrets() && noteReader() {
		fmt.Fprintln(os.Stderr, "note: this holds your subscription addresses and servers, which let anyone use them. `masir export --redact` leaves them out.")
	}
	if to != "" && to != "-" {
		ui.Success("Saved your setup to " + ui.Visual(to) + ".")
	}
	return nil
}

// noteReader reports whether a person is there to read a note.
var noteReader = func() bool {
	return term.IsTerminal(int(os.Stdout.Fd())) || term.IsTerminal(int(os.Stderr.Fd()))
}

// exportSetup describes st as a setup file. notes say what in it won't work elsewhere, or
// couldn't be described at all.
func exportSetup(st *setupState, allSettings bool) (f *setupFile, notes []string, err error) {
	// Every section is there, even when empty: this is all there is.
	f = &setupFile{Version: setupVersion, Settings: map[string]json.RawMessage{}, Subscriptions: []setupSub{},
		Servers: []setupServer{}, Outbounds: []setupItem{}, Inbounds: []setupItem{}, Rules: []setupRule{}}
	note := func(format string, a ...any) { notes = append(notes, fmt.Sprintf(format, a...)) }

	if st.unreadable > 0 {
		note("the daemon can't read %s, so this file doesn't have it all. `masir logs` says which.", counted(st.unreadable, "saved subscription"))
	}
	for _, s := range settingsTable {
		v := s.get(st.settings)
		if v == s.get(st.defaults) && (!allSettings || s.deprecated) {
			continue
		}
		raw, err := json.Marshal(jsonValue(s, v))
		if err != nil {
			return nil, nil, err
		}
		f.Settings[s.key] = raw
	}
	for _, s := range st.subs {
		f.Subscriptions = append(f.Subscriptions, setupSub{Name: s.Name, URL: s.Url, Interval: s.CustomUpdateIntervalMinutes})
	}
	for _, c := range st.own {
		doc, err := ownServerJSON(c)
		if err != nil {
			return nil, nil, err
		}
		f.Servers = append(f.Servers, setupServer{Name: c.Name, Config: doc})
	}
	for _, t := range st.outbounds {
		f.Outbounds = append(f.Outbounds, setupItem{Tag: t.Tag, Config: withoutTag([]byte(t.Json))})
	}
	for _, t := range st.inbounds {
		f.Inbounds = append(f.Inbounds, setupItem{Tag: t.Tag, Config: withoutTag([]byte(t.Json))})
	}
	for _, r := range st.rules {
		out := setupRule{Name: r.RuleTag, Match: json.RawMessage(r.RuleJson), Disabled: r.Disabled}
		if r.Disabled {
			out.DisabledReason = r.DisabledReason
		}
		if pinned, ok := strings.CutPrefix(r.Target, "config:"); ok {
			subID, cfgID := splitKey(pinned)
			ref, here := st.describe(subID, cfgID, r.TargetName)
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
	if a := st.active; a.GetConfigId() != "" {
		if ref, here := st.describe(a.SubscriptionId, a.ConfigId, ""); here {
			f.Active = &ref
		} else {
			note("the active server %q isn't in its subscription any more, so this file doesn't name it.", st.activeName())
		}
	}
	return f, notes, nil
}

// ownServerJSON is the document of one of the person's own servers, as they gave it.
func ownServerJSON(c *pb.SubscriptionConfig) (json.RawMessage, error) {
	res, err := callOnce(func(ctx context.Context, d pb.DaemonServiceClient) (*pb.GetSubscriptionConfigJSONResponse, error) {
		return d.GetSubscriptionConfigJSON(ctx, &pb.GetSubscriptionConfigJSONRequest{SubscriptionId: masird.OwnServersID, ConfigId: c.Id})
	})
	if err != nil {
		return nil, err
	}
	doc := cmp.Or(res.Json, c.OutboundJson)
	if !json.Valid([]byte(doc)) {
		return nil, fail("the daemon has no settings for your server %q", c.Name)
	}
	return json.RawMessage(doc), nil
}

func (f *setupFile) hasSecrets() bool {
	return len(f.Subscriptions)+len(f.Servers)+len(f.Outbounds)+len(f.Inbounds) > 0
}

// redact replaces every secret: what a server needs to be used, and the address of a
// subscription, whose path is its key. A DNS server's address can name the account too, so
// only the default one stays.
func (f *setupFile) redact(publicDNS string) {
	hidden := json.RawMessage(strconv.Quote(redacted))
	for i := range f.Subscriptions {
		f.Subscriptions[i].URL = redacted
	}
	for i := range f.Servers {
		f.Servers[i].Config = hidden
	}
	for i := range f.Outbounds {
		f.Outbounds[i].Config = hidden
	}
	for i := range f.Inbounds {
		f.Inbounds[i].Config = hidden
	}
	if v, ok := f.Settings["dohDns"]; ok && string(v) != strconv.Quote(publicDNS) {
		f.Settings["dohDns"] = hidden
	}
}

// writePrivateFile replaces path with data that only this user can read, whatever the mode
// of the file that was there. A link stays a link: dotfiles are often kept that way.
func writePrivateFile(path string, data []byte) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if fi, err := os.Stat(path); err == nil && !fi.Mode().IsRegular() { // /dev/stdout, a pipe
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		return cmp.Or(err, f.Close())
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".masir-export-*") // made with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = cmp.Or(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
