package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The daemon decides whether the rules can run: before it starts or restarts Xray it
// checks every enabled rule against the installed geo data, and refuses (RULES_BROKEN)
// when one can't be built. Everything here only shows what it found, asks the user, and
// relays the answer.

// inRulesPrompt stops the calls the prompt itself makes from prompting again.
var inRulesPrompt bool

// problemText lists the rules that can't run, each with what is missing under it:
//
//	iran-direct
//	  geoip:in-ir isn't in geoip.dat
func problemText(problems []*pb.RuleProblem) string {
	var lines []string
	for _, p := range problems {
		lines = append(lines, p.RuleTag)
		for _, note := range strings.Split(p.Message, "; ") {
			lines = append(lines, "  "+note)
		}
		if p.Suspended {
			lines = append(lines, "  masir is running without this rule for now")
		}
	}
	return strings.Join(lines, "\n")
}

func problemTags(problems []*pb.RuleProblem) []string {
	tags := make([]string, len(problems))
	for i, p := range problems {
		tags[i] = p.RuleTag
	}
	return tags
}

// confirmTurnOff asks the question of offerToTurnOff; tests answer it themselves.
var confirmTurnOff = ui.Confirm

// offerToTurnOff shows the rules that can't run and asks whether to turn them off. It
// reports whether they were turned off. Nothing is asked without a terminal.
func offerToTurnOff(problems []*pb.RuleProblem, question string) (bool, error) {
	if !interactiveFn() {
		return false, nil
	}
	ui.Note(problemText(problems), ui.Yellow("▲ Rules that can't run"))
	ok, err := confirmTurnOff(question, false)
	if err != nil || !ok {
		return false, err
	}
	return true, turnOff(problems)
}

func turnOff(problems []*pb.RuleProblem) error {
	var why []string
	for _, p := range problems {
		why = append(why, p.Missing...)
	}
	reason := "turned off because the geo data can't build it"
	if len(why) > 0 {
		reason = "turned off because the geo data lacks " + strings.Join(why, ", ")
	}
	_, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetRuleEnabledResponse, error) {
		return c.SetRuleEnabled(ctx, &pb.SetRuleEnabledRequest{RuleTags: problemTags(problems), Enabled: false, Reason: reason})
	})
	if err != nil {
		return err
	}
	ui.Success(fmt.Sprintf("Turned off %s. They stay saved; `masir rules enable <name>` brings one back once it can run.", counted(len(problems), "rule")))
	return nil
}

func counted(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// ofYourRules reads "1 of your rules", "2 of your rules": the phrase doesn't take a plural.
func ofYourRules(n int) string { return fmt.Sprintf("%d of your rules", n) }

// brokenRulesAdvice is what to do about rules that can't run, with their names filled in
// so the command can be run as it is.
func brokenRulesAdvice(problems []*pb.RuleProblem) advice {
	quoted := make([]string, len(problems))
	for i, p := range problems {
		quoted[i] = quoteArg(p.RuleTag)
	}
	return advice{
		text: "To go on, turn them off, or look at them first:",
		cmds: []string{"masir rules disable " + strings.Join(quoted, " "), "masir rules check"},
	}
}

func brokenRulesHeadline(n int) string {
	return fmt.Sprintf("%s can't run with the installed geo data.", capitalize(counted(n, "rule")))
}

// brokenRulesFlow answers the daemon's refusal: it asks the daemon which rules can't run,
// and offers to turn them off. It reports whether the refused call should be tried again.
func brokenRulesFlow() (retry bool, problems []*pb.RuleProblem, err error) {
	inRulesPrompt = true
	defer func() { inRulesPrompt = false }()
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.CheckRulesResponse, error) {
		return c.CheckRules(ctx, &pb.CheckRulesRequest{})
	})
	if err != nil {
		return false, nil, err
	}
	if len(res.Problems) == 0 {
		return true, nil, nil // sorted out since
	}
	retry, err = offerToTurnOff(res.Problems, "Turn these rules off and continue?")
	return retry, res.Problems, err
}

func cmdRulesCheck(a args) error {
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.CheckRulesResponse, error) {
		return c.CheckRules(ctx, &pb.CheckRulesRequest{})
	})
	if err != nil {
		return err
	}
	if res.SavedDiffers {
		return reportSavedFileDiffers(res.Problems)
	}
	rules, err := listRules()
	if err != nil {
		return err
	}
	enabled := 0
	for _, r := range rules {
		if !r.Disabled {
			enabled++
		}
	}
	if len(res.Problems) == 0 {
		ui.Success(fmt.Sprintf("All %s can run with the installed geo data.", counted(enabled, "enabled rule")))
		return nil
	}
	inRulesPrompt = true
	defer func() { inRulesPrompt = false }()
	if off, err := offerToTurnOff(res.Problems, "Turn these rules off?"); err != nil || off {
		return err
	}
	printFailure(fmt.Sprintf("%s of %d can't run with the installed geo data.", capitalize(counted(len(res.Problems), "rule")), enabled),
		problemText(res.Problems), brokenRulesAdvice(res.Problems), "")
	return errReported
}

func cmdRulesDisable(a args) error { return setRulesEnabled(a, false) }
func cmdRulesEnable(a args) error  { return setRulesEnabled(a, true) }

func setRulesEnabled(a args, enable bool) error {
	tags := a.pos
	if a.boolean("all", false) {
		if len(tags) > 0 {
			return fail("pass --all or rule names, not both")
		}
		if a.has("reason") {
			return fail("--reason is kept with a rule; it can't be used with --all")
		}
		return setAllRules(enable)
	}
	if len(tags) == 0 {
		rules, err := listRules()
		if err != nil {
			return err
		}
		var opts []ui.Option[string]
		for _, r := range rules {
			if r.Disabled == enable { // the ones this would change
				hint := ""
				if r.DisabledReason != "" {
					hint = r.DisabledReason
				}
				opts = append(opts, ui.Option[string]{Label: r.RuleTag, Hint: hint, Value: r.RuleTag})
			}
		}
		if len(opts) == 0 {
			if enable {
				ui.Info("No rule is turned off.")
			} else {
				ui.Info("No rules to turn off.")
			}
			return nil
		}
		msg := "Which rules should be turned off?"
		if enable {
			msg = "Which rules should be turned on?"
		}
		picked, err := ui.MultiSelect(msg, opts, nil, true)
		if err != nil {
			return err
		}
		tags = picked
	}
	reason := a.str("reason")
	if reason == "" && !enable {
		reason = "turned off by you"
	}
	_, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SetRuleEnabledResponse, error) {
		return c.SetRuleEnabled(ctx, &pb.SetRuleEnabledRequest{RuleTags: tags, Enabled: enable, Reason: reason})
	})
	if err != nil {
		return err
	}
	verb := "off"
	if enable {
		verb = "on"
	}
	ui.Success(fmt.Sprintf("Turned %s %s.", verb, counted(len(tags), "rule")))
	return nil
}

// setAllRules turns the rules off or on as a whole. Each keeps its own state for later.
func setAllRules(enable bool) error {
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.UpdateSettingsResponse, error) {
		return c.UpdateSettings(ctx, &pb.UpdateSettingsRequest{RulesEnabled: &enable})
	}); err != nil {
		return err
	}
	if enable {
		ui.Success("Rules are on. Any you turned off one by one stay off.")
	} else {
		ui.Success("All rules are off, and stay saved. `masir rules enable --all` turns them back on.")
	}
	return nil
}

// cmdRulesMove changes the order rules are checked in.
func cmdRulesMove(a args) error {
	rules, err := listRules()
	if err != nil {
		return err
	}
	tag := a.arg(0)
	index, err := rulePlace(rules, tag, strings.ToLower(a.arg(1)), a.arg(2))
	if err != nil {
		return err
	}
	err = moveRule(tag, moveIntent(tag, rules, index))
	if errors.Is(err, errRulesChanged) {
		return advised("The rules changed meanwhile, so nothing was moved.", "See them as they are now:", "masir rules list")
	}
	if errors.Is(err, errRulePlaceUnknown) {
		return advised(fmt.Sprintf("The rules changed meanwhile, so %q may be in another place.", tag), "See them as they are now:", "masir rules list")
	}
	if err != nil {
		return err
	}
	now, _ := listRules()
	tags := make([]string, len(now))
	for i, r := range now {
		tags[i] = r.RuleTag
	}
	sayMoved("rule", tag, "", tags, tag)
	return nil
}

// rulePlace returns the place tag gets, from 0, for a place by name or number.
func rulePlace(rules []*pb.RoutingRule, tag, where, other string) (int, error) {
	at, last := rulePosition(rules, tag), len(rules)-1
	if at < 0 {
		return 0, fail("no rule named %q", tag)
	}
	if other != "" && where != "before" {
		return 0, fail("%q takes no other rule; did you mean \"before\"?", where)
	}
	switch where {
	case "first", "top":
		return 0, nil
	case "last", "bottom":
		return last, nil
	case "up":
		return max(at-1, 0), nil
	case "down":
		return min(at+1, last), nil
	case "before":
		if other == "" {
			return 0, fail("name the rule to go before: masir rules move %s before <other>", quoteArg(tag))
		}
		next := rulePosition(rules, other)
		switch {
		case next < 0:
			return 0, fail("no rule named %q", other)
		case next == at:
			return 0, fail("a rule can't go before itself")
		case next > at:
			next-- // it leaves its own place first
		}
		return next, nil
	}
	n, err := strconv.Atoi(where)
	if err != nil || n < 1 || n > len(rules) {
		return 0, fail("a place is first, last, up, down, a number from 1 to %d, or before <other>", len(rules))
	}
	return n - 1, nil
}

func rulesCheckCommands() []*cobra.Command {
	check := leaf("check", "Check that every enabled rule can run with the installed geo data", cmdRulesCheck, cobra.NoArgs)
	disable := leaf("disable [names...]", "Turn rules off without removing them", cmdRulesDisable, cobra.ArbitraryArgs,
		flagSpec{names: []string{"all"}, bool: true, help: "every rule at once; each remembers its own state"},
		flagSpec{names: []string{"reason"}, help: "kept with the rule, so you remember why"})
	enable := leaf("enable [names...]", "Turn rules back on", cmdRulesEnable, cobra.ArbitraryArgs,
		flagSpec{names: []string{"all"}, bool: true, help: "undo `disable --all`"})
	disable.ValidArgsFunction = completeRules
	enable.ValidArgsFunction = completeRules
	return []*cobra.Command{check, disable, enable}
}

// warnIfRulesSuspended tells the user, after an update restarted the daemon, when the
// new daemon is running without rules it can't build. The daemon decides that at start; this
// only reports it, so it doesn't pass unseen.
func warnIfRulesSuspended() {
	st, err := currentStatus()
	if err != nil || len(st.RuleProblems) == 0 {
		return
	}
	ui.Warn(fmt.Sprintf("masir is running without %s that can't run with the installed geo data.", counted(len(st.RuleProblems), "rule")))
	ui.Message(ui.Visual(problemText(st.RuleProblems)))
	ui.Advise("To fix it:", brokenRulesAdvice(st.RuleProblems).cmds)
}

// savedFileAdvice is what to do when the rules file was edited while masir runs: masir
// doesn't re-read it, so it loads at the next start, and rules turned off or fixed in
// the file take effect then.
var savedFileAdvice = advice{
	text: "masir keeps using its own copy until it restarts. To load the file, then look at the rules again:",
	cmds: []string{"masir daemon restart", "masir rules check"},
}

const savedFileNote = "Until then masir runs as before, and an update or a restart will use the saved file."

// reportSavedFileDiffers reports rules that can't run in a saved file that differs from what
// masir runs. Nothing can be turned off from here: the daemon doesn't have those rules.
func reportSavedFileDiffers(problems []*pb.RuleProblem) error {
	if len(problems) == 0 {
		ui.Warn("The saved rules file was edited while masir runs; masir still uses its own copy.")
		ui.Advise("The edited rules can all run. To load them:", []string{"masir daemon restart"})
		return nil
	}
	printFailure(fmt.Sprintf("%s in the saved rules file can't run with the installed geo data.", capitalize(counted(len(problems), "rule"))),
		problemText(problems), savedFileAdvice, savedFileNote)
	return errReported
}

// adviceForBrokenRules is what to do about rules an update found can't run. They usually
// are the daemon's own, but when the saved file was edited under it they are only in the
// file, and the way out is different.
func adviceForBrokenRules(problems []*pb.RuleProblem) (advice, string) {
	inRulesPrompt = true
	defer func() { inRulesPrompt = false }()
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.CheckRulesResponse, error) {
		return c.CheckRules(ctx, &pb.CheckRulesRequest{})
	})
	if err == nil && res.SavedDiffers {
		return savedFileAdvice, "Nothing was installed; what runs now is unchanged. " + savedFileNote
	}
	return brokenRulesAdvice(problems), "Nothing was installed; what runs now is unchanged."
}
