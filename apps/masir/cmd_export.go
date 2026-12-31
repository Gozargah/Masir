package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/term"

	"github.com/spf13/cobra"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-daemon/setupfile"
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
		"It is one change: all of the file is applied, or nothing is, whatever goes wrong. That includes a subscription that can't be downloaded. What is here but not in the file is left alone and listed, unless you pass --prune. " +
		"It never asks anything, and doesn't connect or disconnect: run `masir connect` for that.\n\n" +
		fmt.Sprintf("It exits with 0 when the setup is in place, %d when the file can't be applied, and %d when a subscription can't be downloaded now.", exitInvalidSetup, exitSetupFetch)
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
	c, err := daemon()
	if err != nil {
		return err
	}
	ctx, cancel := rpc()
	defer cancel()
	f, notes, err := setupfile.Export(ctx, c, a.boolean("all-settings", false))
	if err != nil {
		return err
	}
	hide := a.boolean("redact", false)
	if hide {
		f.Redact()
	}
	raw, err := f.Marshal()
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
	if !hide && f.HasSecrets() && noteReader() {
		fmt.Fprintln(os.Stderr, "note: this holds your subscription addresses and servers, which let anyone use them. `masir export --redact` leaves them out.")
	}
	// Nor this, for /dev/stdout and other pipes: as with "-", only a file is saved.
	if fi, err := os.Stat(to); to != "-" && err == nil && fi.Mode().IsRegular() {
		ui.Success("Saved your setup to " + ui.Visual(to) + ".")
	}
	return nil
}

// noteReader reports whether a person is there to read a note.
var noteReader = func() bool {
	return term.IsTerminal(int(os.Stdout.Fd())) || term.IsTerminal(int(os.Stderr.Fd()))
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
