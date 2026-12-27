package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

var (
	unknownCommand  = regexp.MustCompile(`^unknown command "(.*)" for "(.*)"`)
	invalidArgument = regexp.MustCompile(`^invalid argument "(.*)" for "[^-]`) // a flag's own error names the flag
	argumentCount   = regexp.MustCompile(`(\d+) arg\(s\), (?:only )?received (\d+)`)
)

// usageError says what is wrong with a command line in masir's words, where cobra's own are
// about its internals ("accepts 1 arg(s), received 0"), and points at the help of the
// command that was meant.
func usageError(root *cobra.Command, argv []string, err error) error {
	cmd, _, _ := root.Find(argv)
	if cmd == nil {
		cmd = root
	}
	path := cmd.CommandPath()
	usage := func(headline string) error { return advised(headline, "See the usage:", path+" --help") }
	msg := hideAddresses(err.Error())

	if m := unknownCommand.FindStringSubmatch(msg); m != nil {
		if !cmd.HasAvailableSubCommands() {
			return usage(fmt.Sprintf("`%s` takes no arguments, but got %q.", path, m[1]))
		}
		headline := fmt.Sprintf("`%s` has no command %q.", path, m[1])
		if similar := suggestions(cmd, m[1]); len(similar) > 0 {
			return advised(headline, "Did you mean:", similar...)
		}
		return usage(headline)
	}
	if m := invalidArgument.FindStringSubmatch(msg); m != nil && len(cmd.ValidArgs) > 0 {
		valid := make([]string, len(cmd.ValidArgs))
		for i, v := range cmd.ValidArgs {
			valid[i], _, _ = strings.Cut(v, "\t")
		}
		return usage(fmt.Sprintf("%q isn't one of the choices: %s.", m[1], strings.Join(valid, ", ")))
	}
	if m := argumentCount.FindStringSubmatch(msg); m != nil {
		_, takes, _ := strings.Cut(cmd.Use, " ")
		want, _ := strconv.Atoi(m[1])
		if got, _ := strconv.Atoi(m[2]); got < want {
			return usage(fmt.Sprintf("`%s` needs %s.", path, takes))
		}
		return usage(fmt.Sprintf("Too many arguments: `%s` takes only %s.", path, takes))
	}
	return usage(capitalize(msg))
}

// suggestions are the commands whose names are close to what was typed.
func suggestions(cmd *cobra.Command, typed string) []string {
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	var out []string
	for _, name := range cmd.SuggestionsFor(typed) {
		out = append(out, cmd.CommandPath()+" "+name)
	}
	return out
}
