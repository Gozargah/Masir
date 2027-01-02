package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	"github.com/charmbracelet/fang"
	"github.com/spf13/cobra"
)

var version = "dev" // overridden via -ldflags "-X main.version=0.1.0"

var matcherFlags = []flagSpec{
	{names: []string{"domain"}, many: true, help: "websites: example.com, geosite:netflix, keyword:x, regexp:..."},
	{names: []string{"ip"}, many: true, help: "Addresses or CIDRs, e.g. 1.2.3.4, 10.0.0.0/8, geoip:ir"},
	{names: []string{"port"}, many: true, help: "ports or ranges: 443, 1000-2000"},
	{names: []string{"network"}, many: true, help: "Network: tcp, udp, or tcp,udp for both"},
	{names: []string{"protocol"}, many: true, help: "Detected protocols: http, tls, quic, bittorrent"},
	{names: []string{"process"}, many: true, help: "process names or paths (a path ending in / matches a folder)"},
	{names: []string{"app"}, many: true, help: "an app's name or bundle path, e.g. /Applications/Telegram.app/"},
	{names: []string{"source"}, many: true, help: "source IPs or CIDRs"},
	{names: []string{"source-port"}, many: true, help: "source ports"},
}

// exitStatus is set by commands that failed; they report their own errors (see runE).
var exitStatus int

// elevatedResult is set (--elevated-result) when masir runs elevated for another masir
// process, which can't see this one's output (see elevate on Windows): the outcome
// goes to this file. lastErr is what failed.
var elevatedResult, lastErr string

func cliPanicProps(value any, stack []byte) map[string]any {
	return map[string]any{
		"message":            analytics.SanitizeMessage(fmt.Sprint(value)),
		"stack_fingerprint":  analytics.StackFingerprint(stack),
		"component":          "cli",
		"app_version":        version,
		"origin_component":   "cli",
		"origin_app_version": version,
	}
}

func main() {
	defer func() {
		if r := recover(); r != nil {
			if !internalRun() { // the daemon reports its own panics
				captureEvent("cli_panic", cliPanicProps(r, debug.Stack()))
			}
			panic(r)
		}
	}()
	keepTrustedPath()
	ui.SetupBidi()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	appCtx = ctx
	context.AfterFunc(ctx, stop) // a second Ctrl-C ends work that doesn't stop
	ui.Context = ctx
	ui.Interrupted = func() bool { return ctx.Err() != nil }
	// fang parses arguments and renders help; errors that reach it are cobra's usage
	// errors (unknown command, bad flag), which handleError prints in masir's style.
	// The app's permission prompt leaves no trace of the account behind it, but its helpers
	// always name one: only a root that is the person gets a log in root's directory.
	cliLogEnabled = !internalRun() && (!elevated() || rootIsPerson() && !slices.Contains(os.Args, "--user"))
	err := executeCLI(ctx, os.Args[1:])
	stop()
	if elevatedResult != "" {
		writeElevatedResult(err == nil && exitStatus == 0)
	}
	if err != nil {
		os.Exit(1)
	}
	os.Exit(exitStatus)
}

// internalRun reports whether this process is the daemon or an elevated helper, which
// report their own analytics and shouldn't be treated as CLI commands.
func internalRun() bool {
	if len(os.Args) >= 2 && os.Args[1] == "desktop" {
		return true
	}
	if len(os.Args) < 3 || os.Args[1] != "daemon" {
		return false
	}
	switch os.Args[2] {
	case "run", "hold", "sync-service", "sync-self", "check", "import-desktop", "label", "cleanup":
		return true
	}
	return false
}

// mayRunAsRoot reports whether a command is one a privileged masir exists to run: the
// daemon itself, the update helpers, and installing, removing or restoring the service.
// Everything else is a client command, for the person's own account (see rootRefusal).
func mayRunAsRoot(path string) bool {
	switch path {
	case "masir daemon run",
		"masir daemon hold",
		"masir daemon sync-service",
		"masir daemon import-desktop",
		"masir daemon sync-self",
		"masir daemon unit",
		"masir daemon tries-tunnel",
		"masir daemon sync-unit",
		"masir daemon check",
		"masir daemon enable",
		"masir daemon disable",
		"masir daemon rollback",
		"masir daemon label",
		"masir daemon cleanup",
		"masir desktop install-package",
		// An installed service is restarted through the service manager; without one,
		// daemonRestart refuses a root caller itself.
		"masir daemon restart":
		return true
	}
	return false
}

// needsNoDaemon reports whether a command works without the machine's daemon, so whom that
// daemon serves doesn't matter. The app runs the desktop helpers.
func needsNoDaemon(path string) bool {
	return mayRunAsRoot(path) || path == "masir version" || path == "masir licenses" ||
		strings.HasPrefix(path, "masir desktop ")
}

// clientRefusal is why this account can't run the command at path here, or nil.
func clientRefusal(path string) error {
	if err := rootRefusal(path); err != nil || needsNoDaemon(path) {
		return err
	}
	return otherUserRefusal(path)
}

// typedArgs is what the person typed after masir.
var typedArgs []string

// asPerson is the command to run as the person instead: the whole of what they typed, or
// just its path when that isn't known.
func asPerson(path string) string {
	if path == "masir" {
		return "masir --help"
	}
	if len(typedArgs) == 0 {
		return path
	}
	words := []string{"masir"}
	for _, arg := range typedArgs {
		if !plainWord.MatchString(arg) {
			arg = quoteArg(arg)
		}
		words = append(words, arg)
	}
	return strings.Join(words, " ")
}

var plainWord = regexp.MustCompile(`^[\w@%+=:,./-]+$`) // means the same to a shell without quotes

// writeElevatedResult writes "ok" or the error, atomically so the waiting process
// never reads half of it.
func writeElevatedResult(ok bool) {
	msg := "ok"
	if !ok {
		msg = lastErr
		if msg == "" {
			msg = "the elevated masir failed"
		}
	}
	tmp := elevatedResult + ".tmp"
	if os.WriteFile(tmp, []byte(msg), 0o600) == nil {
		_ = os.Rename(tmp, elevatedResult)
	}
}

// jsonOutput distinguishes the boolean output flag from rules' JSON input data.
func jsonOutput(cmd *cobra.Command) bool {
	enabled, _ := cmd.Flags().GetBool("json")
	return enabled
}

// executeCLI shares Fang's usage-error path with command-level regression tests.
func executeCLI(ctx context.Context, argv []string) error {
	typedArgs = argv
	defer func() { typedArgs = nil }()
	root := rootCmd()
	root.SetArgs(argv)
	return fang.Execute(ctx, root, fang.WithVersion(version), fang.WithErrorHandler(func(_ io.Writer, _ fang.Styles, err error) {
		cmd, _, _ := root.Find(argv)
		if cmd != nil && jsonOutput(cmd) {
			exitStatus = reportJSON(usageError(root, argv, err))
			return
		}
		lastErr = err.Error()
		showError(usageError(root, argv, err))
	}))
}

// report prints a command's error the clack way and returns the exit code: 130 when
// the user quit, a codedError's code, 1 otherwise.
func report(err error) int {
	// A coded error is an answer for the caller even when a signal also arrived.
	var ce *codedError
	if errors.As(err, &ce) {
		lastErr = message(err)
		showError(err)
		return ce.code
	}
	switch {
	case cancelled(err):
		lastErr = "cancelled"
		ui.Cancelled()
		return 130
	case errors.Is(err, errReported):
		return 1
	default:
		lastErr = message(err)
		showError(err)
		return 1
	}
}

// reportJSON keeps every diagnostic on stderr, including advice and cancellation.
// It deliberately avoids the terminal UI, whose styled output uses stdout.
func reportJSON(err error) int {
	code, reason := 1, "command_failed"
	var ce *codedError
	if errors.As(err, &ce) {
		// Mirror report: a coded error carries its own exit status even from JSON mode.
		code = ce.code
		reason = codedReason(ce.code)
		if r := errorReason(err); r != "" {
			reason = r
		}
		lastErr = message(err)
	} else {
		switch {
		case cancelled(err):
			code, reason, lastErr = 130, "cancelled", "cancelled"
		case errors.Is(err, errReported):
			lastErr = "The operation failed."
		default:
			lastErr = message(err)
			if r := errorReason(err); r != "" {
				reason = r
			}
		}
	}
	result := struct {
		Code   string `json:"code"`
		Error  string `json:"error"`
		Detail string `json:"detail,omitempty"`
	}{Code: reason, Error: lastErr}
	if verboseErrors && code != 130 && !errors.Is(err, errReported) {
		result.Detail = diagnostics.Redact(err.Error())
	}
	enc := json.NewEncoder(os.Stderr)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(result)
	return code
}

func codedReason(code int) string {
	switch code {
	case exitMismatch:
		return "package_mismatch"
	case exitInstallerBusy:
		return "installer_busy"
	case exitInstallFailed:
		return "install_failed"
	case exitServicePending:
		return "service_pending"
	case exitNotNewer:
		return "not_newer"
	case exitAuthorizationCancelled:
		return "authorization_cancelled"
	case exitUnitPending:
		return "unit_pending"
	case exitUnreachable:
		return "release_unreachable"
	case exitNoConnectivity:
		return "no_connectivity"
	case exitRolledBack:
		return "rolled_back"
	case exitInvalidSetup:
		return "invalid_setup"
	case exitSetupFetch:
		return "subscription_unreachable"
	case 130:
		return "cancelled"
	}
	return "coded_failure"
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "masir",
		Short: "Proxy manager for Xray",
		Long:  "Proxy manager for Xray: subscriptions, routing rules, and a system-wide TUN, run by its daemon (`masir daemon`).",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintf(cmd.OutOrStdout(), "masir %s\n", cmd.Root().Version)
			return cmd.Help()
		},
	}
	// picocolors reads these from os.Args itself; declaring them keeps cobra from rejecting them.
	root.PersistentFlags().BoolVar(&verboseErrors, "verbose", false, "show redacted technical errors on stderr")
	root.PersistentFlags().Bool("color", false, "force colored output")
	root.PersistentFlags().Bool("no-color", false, "disable colored output")
	root.PersistentFlags().StringVar(&elevatedResult, "elevated-result", "", "file for an elevated run's outcome")
	_ = root.PersistentFlags().MarkHidden("elevated-result")
	_ = root.PersistentFlags().MarkHidden("color")
	_ = root.PersistentFlags().MarkHidden("no-color")

	status := leaf("status", "Show the daemon, Xray and connectivity status", cmdStatus, cobra.NoArgs,
		flagSpec{names: []string{"check"}, bool: true, def: true, help: "test connectivity"},
		flagSpec{names: []string{"no-check"}, bool: true, help: "skip the connectivity test"},
		flagSpec{names: []string{"json"}, bool: true, help: "machine-readable output"})

	connect := leaf("connect", "Turn masir on: TUN mode unless --proxy", cmdConnect, cobra.NoArgs,
		flagSpec{names: []string{"proxy", "p"}, bool: true, help: "proxy only, no TUN"},
		flagSpec{names: []string{"tun", "t"}, bool: true, def: true, help: "system-wide TUN"},
		flagSpec{names: []string{"check"}, bool: true, def: true, help: "test connectivity"},
		flagSpec{names: []string{"no-check"}, bool: true, help: "skip the connectivity test"},
		flagSpec{names: []string{"yes", "y"}, bool: true, help: "in a remote session: keep the tunnel without asking"},
		flagSpec{names: []string{"confirm-within"}, help: "in a remote session: seconds to confirm the tunnel (default 20)"})
	connect.Aliases = []string{"start"}
	connect.Example = "# Route all system traffic through masir (TUN)\n" +
		"masir connect\n" +
		"# Only apps set to use the proxy port\n" +
		"masir connect --proxy\n" +
		"# Over SSH, have a minute to confirm that you still get through\n" +
		"masir connect --confirm-within 60"

	disconnect := leaf("disconnect", "Turn masir off; the daemon keeps running", cmdDisconnect, cobra.NoArgs)
	disconnect.Aliases = []string{"stop"}

	useFlags := []flagSpec{
		{names: []string{"fastest"}, bool: true, help: "test every proxy and use the fastest"},
		{names: []string{"json"}, bool: true, help: "one JSON object instead of the confirmation line"},
	}
	use := leaf("use [id|name]", "Switch the active proxy", cmdUse, cobra.MaximumNArgs(1), useFlags...)
	use.ValidArgsFunction = completeNodes
	use.Example = "# Pick from a list, with live latency\n" +
		"masir use\n" +
		"# Test every proxy, use the quickest\n" +
		"masir use --fastest\n" +
		"# Use a proxy by its name, or by its id (from `masir server list`)\n" +
		"masir use Frankfurt\n" +
		"masir use 737e3ea15f56\n" +
		"# Machine-readable result, for scripts\n" +
		"masir use 737e3ea15f56 --json"

	mode := leaf("mode [proxy|direct]", "Where traffic no rule matches goes", cmdMode, cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		flagSpec{names: []string{"json"}, bool: true, help: "print the current mode as JSON"})
	mode.ValidArgs = []string{"proxy\tunmatched traffic goes through the active proxy", "direct\tunmatched traffic skips the proxy"}
	mode.Example = "# Everything not matched by a rule uses the proxy\n" +
		"masir mode proxy\n" +
		"# Print the current mode\n" +
		"masir mode"

	subUse := leaf("use [id|name]", "Same as `masir use`", cmdUse, cobra.MaximumNArgs(1), useFlags...)
	subUse.ValidArgsFunction = completeNodes
	subUpdate := leaf("update [name]", "Refresh one subscription, or all", cmdSubUpdate, cobra.MaximumNArgs(1),
		flagSpec{names: []string{"name"}, help: "only this subscription"})
	subUpdate.ValidArgsFunction = completeSubs
	_ = subUpdate.RegisterFlagCompletionFunc("name", completeSubs)
	subRemove := leaf("remove [names...]", "Remove subscriptions", cmdSubRemove, cobra.ArbitraryArgs)
	subRemove.Aliases = []string{"rm"}
	subRemove.ValidArgsFunction = completeSubs
	subList := leaf("list", "List subscriptions with traffic and expiry", cmdSubList, cobra.NoArgs,
		flagSpec{names: []string{"nodes"}, bool: true, help: "also list each config with its id"},
		flagSpec{names: []string{"json"}, bool: true, help: "one JSON object instead of the tree"})
	subList.Aliases = []string{"ls"}
	subAdd := leaf("add [url]", "Add a subscription, or a single server from its share link", cmdSubAdd, cobra.MaximumNArgs(1),
		flagSpec{names: []string{"name"}, help: "a name; default: the provider's title"},
		flagSpec{names: []string{"interval"}, help: "refresh every N minutes (5 to 43200); default: the subInterval setting"})
	subAdd.Example = "# Add a subscription; its name comes from the provider\n" +
		"masir sub add https://example.com/sub\n" +
		"# Name it, and refresh it every 6 hours\n" +
		"masir sub add https://example.com/sub --name Work --interval 360"
	subTest := leaf("test [name]", "Test a subscription's servers (or all) without selecting one", cmdSubTest, cobra.MaximumNArgs(1),
		flagSpec{names: []string{"json"}, bool: true, help: "one JSON array instead of the table"})
	subTest.ValidArgsFunction = completeSubs
	subTest.Example = "# Test every server of one subscription\n" +
		"masir sub test Sweden\n" +
		"# Machine-readable, for scripts and the widget\n" +
		"masir sub test --json"
	subEdit := leaf("edit [name]", "Change a subscription's name, address or refresh interval", cmdSubEdit, cobra.MaximumNArgs(1),
		flagSpec{names: []string{"rename"}, help: "a new name"},
		flagSpec{names: []string{"url"}, help: "a new address; it is fetched before it is saved"},
		flagSpec{names: []string{"interval"}, help: "refresh every N minutes (5 to 43200), or \"default\""})
	subEdit.ValidArgsFunction = completeSubs
	subEdit.Example = "# Choose what to change from a menu\n" +
		"masir sub edit\n" +
		"# Rename it, and refresh it every 6 hours\n" +
		"masir sub edit Work --rename Office --interval 360"
	subMove := leaf("move <name> <where> [other]", "Move a subscription: first, last, up, down, or before another one", cmdSubMove, cobra.RangeArgs(2, 3))
	subMove.ValidArgsFunction = completeSubMove
	subMove.Example = "# List this subscription above every other one\n" +
		"masir sub move Work first\n" +
		"# Put it right above another one\n" +
		"masir sub move Work before Sweden"
	sub := group("sub", "List and manage subscriptions", subAdd, subList, subEdit, subMove, subResetOrderCommand(), subUpdate, subRemove, subUse, subTest)
	listByDefault(sub, cmdSubList,
		flagSpec{names: []string{"nodes"}, bool: true, help: "also list each config with its id"},
		flagSpec{names: []string{"json"}, bool: true, help: "one JSON object instead of the tree"})
	sub.Aliases = []string{"subscription", "subs"}

	targetFlags := []flagSpec{
		{names: []string{"outbound", "o"}, help: "proxy, direct, block, a proxy id, or outbound:<tag>"},
		{names: []string{"via"}, help: "pin to a proxy, by its id or name"},
		{names: []string{"if-missing"}, help: "when a pinned proxy leaves its subscription: block (default) or proxy, the active one"},
	}
	rulesAdd := leaf("add", "Add a rule (a wizard in a terminal, or flags)", cmdRulesAdd, cobra.NoArgs,
		append(append(clone(matcherFlags), targetFlags...),
			flagSpec{names: []string{"name"}, help: "the rule's name; default: generated"},
			flagSpec{names: []string{"json"}, help: "the rule's match as xray JSON"})...)
	rulesEdit := leaf("edit [name]", "Change a rule (a menu in a terminal, or flags)", cmdRulesEdit, cobra.MaximumNArgs(1),
		append(append(clone(matcherFlags), targetFlags...),
			flagSpec{names: []string{"rename"}, help: "a new name"},
			flagSpec{names: []string{"json"}, help: "replace the match with xray JSON"},
			flagSpec{names: []string{"append"}, bool: true, help: "add matcher values instead of replacing them"},
			flagSpec{names: []string{"unset"}, many: true, help: "drop a matcher: domain, ip, port, ..."})...)
	rulesEdit.ValidArgsFunction = completeRules
	for _, c := range []*cobra.Command{rulesAdd, rulesEdit} {
		_ = c.RegisterFlagCompletionFunc("via", completeVia)
		_ = c.RegisterFlagCompletionFunc("network", cobra.FixedCompletions([]string{"tcp", "udp", "tcp,udp\tboth"}, cobra.ShellCompDirectiveNoFileComp))
	}
	_ = rulesEdit.RegisterFlagCompletionFunc("unset", cobra.FixedCompletions(orderedFlags, cobra.ShellCompDirectiveNoFileComp))
	rulesEdit.Example = "# Change a rule from a menu\n" +
		"masir rules edit netflix\n" +
		"# Add another website to it\n" +
		"masir rules edit netflix --domain hulu.com --append\n" +
		"# Rename it and send its traffic through the active proxy\n" +
		"masir rules edit netflix --rename streaming -o proxy"
	rulesAdd.Example = "# Build a rule step by step\n" +
		"masir rules add\n" +
		"# Send Iranian websites direct\n" +
		"masir rules add --domain geosite:category-ir -o direct\n" +
		"# Send Russian websites through the proxy\n" +
		"masir rules add --domain geosite:category-ru -o proxy\n" +
		"# Send Telegram, with its helper processes, through the proxy\n" +
		"masir rules add --app /Applications/Telegram.app/ -o proxy\n" +
		"# Always use one specific proxy for Netflix\n" +
		"masir rules add --domain netflix.com --via 737e3ea15f56"
	rulesList := leaf("list", "List rules in match order", cmdRulesList, cobra.NoArgs,
		flagSpec{names: []string{"json"}, bool: true, help: "machine-readable output"})
	rulesList.Aliases = []string{"ls"}
	rulesRemove := leaf("remove [names...]", "Remove rules", cmdRulesRemove, cobra.ArbitraryArgs)
	rulesRemove.Aliases = []string{"rm"}
	rulesRemove.ValidArgsFunction = completeRules
	rulesMove := leaf("move <name> <where> [other]", "Move a rule: first, last, up, down, a number, or before another one", cmdRulesMove, cobra.RangeArgs(2, 3))
	rulesMove.ValidArgsFunction = completeRuleMove
	rulesMove.Example = "# Check this rule before every other one\n" +
		"masir rules move netflix first\n" +
		"# Check it right before another one, as the first match wins\n" +
		"masir rules move netflix before streaming\n" +
		"# Make it the third rule\n" +
		"masir rules move netflix 3"
	rulesTest := leaf("test <domain|ip>", "Show where traffic to a destination goes, and which rule decides", cmdRulesTest, cobra.ExactArgs(1),
		flagSpec{names: []string{"port"}, help: "Destination port (default 443)"},
		flagSpec{names: []string{"network"}, help: "Network: tcp (default) or udp"},
		flagSpec{names: []string{"json"}, bool: true, help: "one JSON object"})
	rulesTest.Example = "# Where does Netflix go?\n" +
		"masir rules test netflix.com\n" +
		"# Check a UDP destination\n" +
		"masir rules test 8.8.8.8 --port 53 --network udp"
	rules := group("rules", "List and manage routing rules", append([]*cobra.Command{rulesAdd, rulesList, rulesEdit, rulesMove, rulesTest, rulesRemove}, rulesCheckCommands()...)...)
	listByDefault(rules, cmdRulesList, flagSpec{names: []string{"json"}, bool: true, help: "machine-readable output"})

	settingsList := leaf("list", "Show every setting", cmdSettingsList, cobra.NoArgs,
		flagSpec{names: []string{"json"}, bool: true, help: "one JSON object"})
	settingsList.Aliases = []string{"ls"}
	settingsGet := leaf("get <key>", "Print one setting", cmdSettingsGet, cobra.ExactArgs(1))
	settingsSet := leaf("set <key> <value...>", "Change a setting", cmdSettingsSet, cobra.MinimumNArgs(2))
	settingsSet.Example = "# Move the proxy to another port\n" +
		"masir settings set mixedPort 7891\n" +
		"# Stop sharing the proxy with other devices\n" +
		"masir settings set allowLan off\n" +
		"# Several values for a list setting\n" +
		"masir settings set dnsServers 1.1.1.1 9.9.9.9"
	settingsReset := leaf("reset <key>", "Put a setting back to its default", cmdSettingsReset, cobra.ExactArgs(1))
	for _, c := range []*cobra.Command{settingsGet, settingsSet, settingsReset} {
		c.ValidArgsFunction = completeSettingKeys
	}
	settingsSet.ValidArgsFunction = completeSetting
	settings := group("settings", "View or change settings (a menu in a terminal)",
		settingsList, settingsGet, settingsSet, settingsReset)
	settings.Args = cobra.NoArgs
	settings.RunE = runE(cmdSettings)

	getConfig := leaf("get-config", "Print what masir runs as a config for your own Xray", cmdGetConfig, cobra.NoArgs,
		flagSpec{names: []string{"raw"}, bool: true, help: "the config of masir's own Xray, with the parts only masir reads, for a bug report"})
	getConfig.Example = "# Save it, and run it with your own Xray once masir is off\n" +
		"masir get-config > config.json\n" +
		"xray run -c config.json"
	getConfig.Aliases = []string{"config"}

	// Starting a daemon turns a saved tunnel on, as connecting does.
	onTrial := []flagSpec{
		{names: []string{"yes", "y"}, bool: true, help: "don't ask; in a remote session, keep a tunnel that comes up"},
		{names: []string{"confirm-within"}, help: "in a remote session: seconds to confirm a tunnel that comes up (default 20)"}}
	restart := leaf("restart", "Restart the daemon", daemonRestart, cobra.NoArgs, onTrial...)
	restart.Aliases = []string{"reload"}
	asks := elevationHelp()
	enable := leaf("enable", "Install as a root service (needed for TUN)"+asks, daemonEnable, cobra.NoArgs,
		flagSpec{names: []string{"user"}, help: "The uid to serve (default: you)"},
		flagSpec{names: []string{"confirmed"}, bool: true, help: "Stopping the daemon for installation was already confirmed"},
		flagSpec{names: []string{"watched"}, bool: true, help: "The masir that asked for permission watches over the tunnel"})
	addFlags(enable, onTrial)
	_ = enable.Flags().MarkHidden("confirmed")
	_ = enable.Flags().MarkHidden("watched")
	enable.Aliases = []string{"install"}
	disable := leaf("disable", "Remove the root service"+asks, daemonDisable, cobra.NoArgs,
		flagSpec{names: []string{"user"}, help: "The uid the service serves (default: read from the service)"},
		flagSpec{names: []string{"ports"}, bool: true, help: "Wait for the ports the service was using (default: yes)"},
		flagSpec{names: []string{"stopped"}, bool: true, help: "The service's daemon has already stopped"})
	_ = disable.Flags().MarkHidden("ports")
	_ = disable.Flags().MarkHidden("stopped")
	disable.Aliases = []string{"uninstall"}
	runDaemon := leaf("run", "Run the daemon in the foreground", daemonRun, cobra.NoArgs,
		flagSpec{names: []string{"user"}, help: "As root: the user to serve (name or uid); default: the account behind sudo or doas"},
		flagSpec{names: []string{"idle"}, bool: true, help: "Start with masir off and Xray down until it's turned on"},
		flagSpec{names: []string{"detach"}, help: "Run in the background with this log file, and return at once"})
	runDaemon.Hidden = true // the background daemon and the service run this
	holdCmd := leaf("hold", "Keep traffic from leaving around the tunnel while the daemon restarts", daemonHold, cobra.NoArgs,
		flagSpec{names: []string{"user"}, help: "The uid the daemon serves"})
	holdCmd.Hidden = true // an update runs it, for as long as the restart takes
	syncSvc := leaf("sync-service", "Copy a new masir binary into the system service's location", daemonSyncService, cobra.NoArgs,
		flagSpec{names: []string{"from"}, help: "The new masir binary"},
		flagSpec{names: []string{"user"}, help: "The uid the service serves"})
	syncSvc.Hidden = true // masir update runs it with root rights
	syncSelf := leaf("sync-self", "Replace a masir binary with a staged one", daemonSyncSelf, cobra.NoArgs,
		flagSpec{names: []string{"from"}, help: "The new masir binary"},
		flagSpec{names: []string{"to"}, help: "The binary to replace; default: this masir"},
		flagSpec{names: []string{"cleanup-source"}, bool: true, help: "Remove a private CLI update snapshot after successful replacement"},
		flagSpec{names: []string{"service-user"}, help: "Update the system service with it, which serves this uid"})
	syncSelf.Hidden = true // masir update runs it with root rights
	unitCmd := leaf("unit", "Print the service definition this build installs", daemonUnit, cobra.NoArgs,
		flagSpec{names: []string{"user"}, help: "The uid the service serves"})
	unitCmd.Hidden = true // an update compares it with the installed definition
	syncUnitCmd := leaf("sync-unit", "Rewrite the installed service definition from the service's binary", daemonSyncUnit, cobra.NoArgs,
		flagSpec{names: []string{"user"}, help: "The uid the service serves"},
		flagSpec{names: []string{"retry"}, bool: true, help: "Retry loading the Linux service definition"})
	syncUnitCmd.Hidden = true // an update applies a definition that changed
	cleanup := leaf("cleanup", "Remove what a killed daemon left in the system's network", daemonCleanup, cobra.NoArgs)
	cleanup.Hidden = true // masir disconnect runs it with root rights
	checkRules := leaf("check", "Answer whether the rules on stdin can run (a daemon asks a new version this)", daemonCheck, cobra.NoArgs)
	checkRules.Hidden = true // the daemon runs it on a downloaded version before installing it
	triesTunnelCmd := leaf("tries-tunnel", "Answer whether this daemon can try a saved tunnel before keeping it", daemonTriesTunnel, cobra.NoArgs)
	triesTunnelCmd.Hidden = true // another version asks the service's binary
	importDesktop := leaf("import-desktop", "Install signed desktop components into a legacy service", daemonImportDesktop, cobra.NoArgs,
		flagSpec{names: []string{"from"}, help: "The signed desktop component directory"},
		flagSpec{names: []string{"user"}, help: "The user the service serves"})
	importDesktop.Hidden = true
	daemonGroup := group("daemon", "Manage the masir daemon",
		leaf("start", "Start the daemon in the background", daemonStart, cobra.NoArgs, onTrial...),
		leaf("stop", "Stop the daemon", daemonStop, cobra.NoArgs),
		restart,
		leaf("rollback", "Put the service's previous version back after a failed update", daemonRollback, cobra.NoArgs),
		leaf("label", "Relabel the service binary for SELinux and restart"+asks, daemonLabel, cobra.NoArgs),
		enable, disable, runDaemon, holdCmd, syncSvc, syncSelf, unitCmd, syncUnitCmd, cleanup, checkRules, triesTunnelCmd, importDesktop)

	targetArg := cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs)
	targets := []string{"masir\tthe app itself", "geo\tgeosite.dat and geoip.dat"}
	control := func(use, short string, fn func(args) error) *cobra.Command {
		c := leaf(use+" [masir|geo]", short, fn, targetArg)
		c.ValidArgs = targets
		return c
	}
	updateGeo := leaf("geo", "Download the latest geosite.dat and geoip.dat from Loyalsoldier/v2ray-rules-dat", cmdUpdateGeo, cobra.NoArgs,
		flagSpec{names: []string{"force"}, bool: true, help: "download even if the installed files are current"},
		flagSpec{names: []string{"disable-broken-rules"}, bool: true, help: "turn off the rules the new data can't build, and install it anyway"})
	updateStatus := control("status", "Show update jobs, following one that's running", cmdUpdateStatus)
	updateCmd := group("update", "Update masir and bundled geo data, or refresh geo data separately",
		updateGeo,
		control("pause", "Pause a download; it resumes where it stopped", cmdUpdatePause),
		control("resume", "Resume a paused update", cmdUpdateResume),
		control("stop", "Stop an update and delete what it downloaded", cmdUpdateStop),
		updateStatus)
	updateCmd.Args = cobra.NoArgs
	updateCmd.RunE = runE(cmdUpdate)
	addFlags(updateCmd, []flagSpec{
		{names: []string{"check"}, bool: true, help: "only report whether a newer version exists"},
		{names: []string{"json"}, bool: true, help: "with --check: one JSON object"},
		{names: []string{"yes", "y"}, bool: true, help: "install without asking"},
		{names: []string{"force"}, bool: true, help: "install even if not newer, or over a development build"},
		{names: []string{"channel"}, help: "check or install from stable or beta for this run only"},
	})
	_ = updateCmd.RegisterFlagCompletionFunc("channel", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{
			"stable\tonly tested releases",
			"beta\tinclude pre-releases",
		}, cobra.ShellCompDirectiveNoFileComp
	})
	updateCmd.Example = "# Install the latest release and bundled geo data\n" +
		"masir update\n" +
		"# Is there something newer?\n" +
		"masir update --check\n" +
		"# Check or install from the beta channel for this run\n" +
		"masir update --check --channel beta\n" +
		"# Refresh geosite.dat and geoip.dat\n" +
		"masir update geo\n" +
		"# Control a download that's in progress\n" +
		"masir update pause\n" +
		"masir update resume"

	// Help lists commands in this order, most used first; cobra appends completion and help.
	cobra.EnableCommandSorting = false
	logs := leaf("logs", "Show recent Masir activity, then follow it", cmdLogs, cobra.NoArgs,
		flagSpec{names: []string{"follow"}, bool: true, def: true, help: "keep printing new entries"},
		flagSpec{names: []string{"no-follow"}, bool: true, help: "print the recent log and exit"},
		flagSpec{names: []string{"level"}, help: "only this level and above: debug, info, warn, error"},
		flagSpec{names: []string{"lines", "n"}, help: "how many recent entries to show (default 200)"},
		flagSpec{names: []string{"json"}, bool: true, help: "one JSON object per entry"})
	logs.Aliases = []string{"log"}
	_ = logs.RegisterFlagCompletionFunc("level", cobra.FixedCompletions([]string{"debug", "info", "warn", "error"}, cobra.ShellCompDirectiveNoFileComp))
	root.AddCommand(connect, disconnect, status,
		leaf("doctor", "Check the installation and the network path, and suggest fixes", cmdDoctor, cobra.NoArgs,
			flagSpec{names: []string{"json"}, bool: true, help: "one JSON object"},
			flagSpec{names: []string{"all"}, bool: true, help: "include checks that do not apply here"}),
		use, mode, sub, serverCommands(), rules, settings,
		leaf("traffic", "Show how much passes through masir, live", cmdTraffic, cobra.NoArgs,
			flagSpec{names: []string{"json"}, bool: true, help: "one JSON object a second"}),
		logs,
		daemonGroup, updateCmd, getConfig)
	root.AddCommand(setupCommands()...)
	root.AddCommand(leaf("menu", "Pick a command from an interactive menu", func(args) error { return menu() }, cobra.NoArgs),
		leaf("version", "Print the versions of masir, its daemon and Xray", cmdVersion, cobra.NoArgs,
			flagSpec{names: []string{"json"}, bool: true, help: "one JSON object"}),
		leaf("licenses", "Show the licenses of the software and data masir contains", cmdLicenses, cobra.NoArgs))
	root.AddCommand(desktopCommands()...)
	return root
}

// leaf is a command that runs fn with what cobra parsed.
func leaf(use, short string, fn func(args) error, positional cobra.PositionalArgs, flags ...flagSpec) *cobra.Command {
	c := &cobra.Command{Use: use, Short: short, Args: positional, RunE: runE(fn)}
	addFlags(c, flags)
	return c
}

// listByDefault makes a bare group command list its items, as `masir sub` and
// `masir rules` do, taking the same flags as its list subcommand.
func listByDefault(c *cobra.Command, list func(args) error, flags ...flagSpec) {
	c.Args = cobra.NoArgs
	c.RunE = runE(list)
	addFlags(c, flags)
}

// group is a command that only holds subcommands.
func group(use, short string, subs ...*cobra.Command) *cobra.Command {
	c := &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs, SuggestionsMinimumDistance: 2,
		// Without this, cobra answers an unknown subcommand with help and success.
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	c.AddCommand(subs...)
	return c
}

// onlyLooks reports whether a command reads and prints, and so should leave no trace. The
// analytics notice, which records that it was shown, waits for a command that does more.
func onlyLooks(path string) bool {
	switch path {
	case "masir version", "masir completion", "masir status", "masir logs", "masir doctor", "masir licenses", "masir daemon stop", "masir export":
		return true
	}
	return false
}

// runE runs fn and reports its error itself, so fang's error path is left to cobra's
// usage errors and command failures always look like the rest of masir.
func runE(fn func(args) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, pos []string) error {
		a := argsFrom(cmd, pos)
		reportError := report
		previousJSONMode := jsonDiagnosticMode
		jsonDiagnosticMode = jsonOutput(cmd)
		defer func() { jsonDiagnosticMode = previousJSONMode }()
		if jsonOutput(cmd) {
			reportError = reportJSON
		}
		if err := clientRefusal(cmd.CommandPath()); err != nil {
			exitStatus = reportError(err)
			return nil
		}
		if !jsonOutput(cmd) && !cmd.Hidden && !onlyLooks(cmd.CommandPath()) {
			maybeAnalyticsNotice()
		}
		if err := fn(a); err != nil {
			if _, ok := asUserError(err); !ok {
				cliDiagnostic(cmd.CommandPath(), err)
			}
			exitStatus = reportError(err)
		}
		return nil
	}
}

func clone(specs []flagSpec) []flagSpec { return append([]flagSpec(nil), specs...) }

func cmdVersion(a args) error {
	v := struct {
		Masir  string `json:"masir"`
		Daemon string `json:"daemon,omitempty"`
		Xray   string `json:"xrayCore,omitempty"`
	}{Masir: version}
	if c, ok := runningDaemon(); ok {
		if st, err := promptStatus(c); err == nil {
			v.Daemon, v.Xray = st.GetVersion(), st.GetXrayVersion()
		}
	}
	if a.boolean("json", false) {
		return json.NewEncoder(os.Stdout).Encode(v)
	}
	fmt.Printf("masir %s\n", v.Masir)
	if v.Daemon != "" {
		fmt.Printf("daemon %s\nxray-core %s\n", v.Daemon, v.Xray)
	}
	return nil
}
