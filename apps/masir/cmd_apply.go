package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	masird "github.com/Gozargah/Masir/libs/masir-daemon"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// applyResult is what apply did, for --json.
type applyResult struct {
	Changed    bool          `json:"changed"` // with dryRun: would change
	DryRun     bool          `json:"dryRun"`
	Changes    []setupChange `json:"changes"`
	NotApplied []setupChange `json:"notApplied"` // what a failure left undone
	NotInFile  []setupChange `json:"notInFile"`  // here, and left alone
	Unresolved []string      `json:"unresolved"` // in the file, and can't be applied here
}

func cmdApply(a args) error {
	from, asJSON, dry := a.arg(0), a.boolean("json", false), a.boolean("dry-run", false)
	raw, err := readSetup(from, os.Stdin, func(path string) (io.ReadCloser, error) { return os.Open(path) })
	if err != nil {
		if errors.As(err, new(*codedError)) {
			return err
		}
		return fail("can't read the setup: %v", err)
	}
	f, err := parseSetup(raw)
	if err != nil {
		return err
	}
	st, err := loadSetupState()
	if err != nil {
		return err
	}
	want, problems := f.check(st.status.GetPrivileged())
	if len(problems) > 0 {
		return badSetup(problems...)
	}
	prune := a.boolean("prune", false)
	plan := planSetup(want, st, prune)
	if problems := append(plan.problems, daemonProblems(want, st, plan, prune)...); len(problems) > 0 {
		return badSetup(problems...)
	}
	if st.unreadable > 0 {
		fmt.Fprintf(os.Stderr, "warning: the daemon can't read %s, so one the file has may be added again. `masir logs` says which.\n", counted(st.unreadable, "saved subscription"))
	}

	say := func(line string) {
		if !asJSON {
			fmt.Println(line)
		}
	}
	res := applyResult{DryRun: dry, Changes: []setupChange{}, NotApplied: []setupChange{}}
	var failed error
	if dry {
		for _, s := range plan.steps {
			for _, ch := range s.changes {
				say(changeLine(ch))
			}
			res.Changes = append(res.Changes, s.changes...)
		}
	} else {
		plan, failed = applyPlan(want, plan, prune, &res, asJSON)
	}
	res.Changed = len(res.Changes) > 0
	res.NotInFile = append([]setupChange{}, plan.extras...)
	res.Unresolved = append([]string{}, plan.unresolved...)
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(res); err != nil {
			return err
		}
	}
	if failed != nil {
		return failed
	}
	if len(res.NotInFile) > 0 {
		if prune {
			say("\nNot in the file, and kept all the same:")
		} else {
			say("\nNot in the file, and left as they are (--prune removes them):")
		}
		for _, ch := range res.NotInFile {
			say("  " + ui.Visual(ch.text()))
		}
	}
	if len(res.Unresolved) > 0 {
		done := "Everything else in the file is in place."
		if dry {
			done = "Nothing was changed."
		}
		return coded(exitSetupPartial, &userError{headline: "Some of the setup can't be applied here.",
			details: hideAddresses(strings.Join(res.Unresolved, "\n")), note: done,
			advice: advice{"The servers there are, with their names:", []string{"masir server list"}}})
	}
	if !asJSON {
		applyOutcome(len(res.Changes), dry, st.settings.GetPower())
	}
	if res.Changed && a.boolean("exit-code", false) {
		exitStatus = exitSetupChanged
	}
	return nil
}

func applyOutcome(changes int, dry, on bool) {
	switch {
	case changes == 0:
		ui.Success("Nothing to change: masir already matches the file.")
	case dry:
		ui.Info(fmt.Sprintf("%s would be made. Nothing was changed.", counted(changes, "change")))
	default:
		ui.Success(fmt.Sprintf("The setup is in place: %s.", counted(changes, "change")))
		if !on {
			ui.Info("masir is off. `masir connect` turns it on.")
		}
	}
}

func changeLine(ch setupChange) string {
	mark := map[string]string{"add": ui.Green("+"), "change": ui.Yellow("~"), "remove": ui.Red("-")}[ch.Op]
	return mark + " " + ui.Visual(ch.text())
}

// daemonProblems asks the daemon's own code whether it would save what the plan adds or
// changes. What is here already isn't held against the file.
func daemonProblems(w *setupWant, st *setupState, plan *setupPlan, prune bool) []string {
	items := func(want []setupItem) (out []masird.SetupItem) {
		for _, it := range want {
			out = append(out, masird.SetupItem{Tag: it.Tag, Config: it.Config})
		}
		return out
	}
	inbounds, outbounds := items(w.Inbounds), items(w.Outbounds)
	if !prune || w.Outbounds == nil { // a rule in the file may use one that is only here
		for _, t := range st.outbounds {
			if !slices.ContainsFunc(w.Outbounds, func(it setupItem) bool { return it.Tag == t.Tag }) {
				outbounds = append(outbounds, masird.SetupItem{Tag: t.Tag, Config: json.RawMessage(t.Json)})
			}
		}
	}
	rules := make([]masird.SetupRule, len(w.Rules))
	for i, r := range w.Rules {
		target := r.Target
		if r.Via != nil {
			target = "config:a/server" // looked up by the plan
		}
		rules[i] = masird.SetupRule{Name: r.Name, Match: r.Match, Target: target}
	}
	var out []string
	for _, p := range masird.CheckSetup(st.status.GetGeoDir(), inbounds, outbounds, rules) {
		if plan.touched[p.Kind+" "+p.Name] {
			out = append(out, fmt.Sprintf("%s %q: %s.", capitalize(p.Kind), p.Name, strings.TrimSuffix(p.Message, ".")))
		}
	}
	return out
}

// applyPlan runs the plan and fills res. It returns the plan that was in force at the end,
// for what it leaves alone, and stops at the first request the daemon refuses.
func applyPlan(want *setupWant, plan *setupPlan, prune bool, res *applyResult, quiet bool) (*setupPlan, error) {
	sources := slices.DeleteFunc(slices.Clone(plan.steps), func(s setupStep) bool { return !s.source })
	rest := slices.DeleteFunc(slices.Clone(plan.steps), func(s setupStep) bool { return s.source })
	if err := runSteps(sources, rest, res, quiet); err != nil {
		return plan, err
	}
	if len(sources) > 0 {
		// The servers are here now, so what names one can be looked up.
		st, err := loadSetupState()
		if err != nil {
			return plan, stopped("Couldn't read the new state.", err, rest, res)
		}
		plan = planSetup(want, st, prune)
		plan.unresolved = append(plan.unresolved, plan.problems...)
		rest = slices.DeleteFunc(plan.steps, func(s setupStep) bool { return s.source })
	}
	return plan, runSteps(rest, nil, res, quiet)
}

func runSteps(steps, after []setupStep, res *applyResult, quiet bool) error {
	sp := &ui.Spinner{}
	defer func() { sp.Clear() }() // the lines around it say how it ended
	for i, s := range steps {
		if !quiet && s.source { // a provider can take a while to answer
			doing := "Applying: " + ui.Visual(s.changes[0].text())
			if i == 0 {
				sp = ui.Spin(doing)
			}
			sp.Message(doing)
		}
		_, err := callOnce(func(ctx context.Context, c pb.DaemonServiceClient) (struct{}, error) {
			return struct{}{}, s.run(ctx, c)
		})
		if err != nil {
			return stopped(couldNot(s), err, append(slices.Clone(steps[i:]), after...), res)
		}
		if !quiet {
			resume := ui.PauseSpinner()
			for _, ch := range s.changes {
				fmt.Println(changeLine(ch))
			}
			resume()
		}
		res.Changes = append(res.Changes, s.changes...)
	}
	return nil
}

func couldNot(s setupStep) string {
	var names []string
	for _, ch := range s.changes {
		if ch.Kind == "active server" {
			return "Couldn't switch the active server."
		}
		if ch.Kind == "setting" {
			names = append(names, ch.Name)
		} else {
			names = append(names, fmt.Sprintf("%q", ch.Name))
		}
	}
	ch := s.changes[0]
	kind := ch.Kind
	if len(names) > 1 {
		kind += "s"
	}
	return fmt.Sprintf("Couldn't %s the %s %s.", ch.Op, kind, strings.Join(names, ", "))
}

// stopped reports a request that failed: what is applied by then, and what isn't.
func stopped(headline string, err error, left []setupStep, res *applyResult) error {
	for _, s := range left {
		res.NotApplied = append(res.NotApplied, s.changes...)
	}
	quit := cancelled(err)
	if quit && len(res.Changes) == 0 {
		return err
	}
	if !quit {
		cliDiagnostic("Apply a setup", err)
	}
	reason, adv := describe(err)
	if len(left) > 0 && left[0].changes[0].Kind == "subscription" {
		reason = subscriptionFailure(err)
		if !strings.Contains(err.Error(), "connection error") {
			adv = advice{} // it is about refreshing one that is here
		}
	}
	switch status.Code(err) {
	case codes.InvalidArgument, codes.NotFound, codes.AlreadyExists, codes.FailedPrecondition, codes.Aborted:
		if errorReason(err) == "" { // the daemon's own words say what to correct
			reason = sentence(status.Convert(err).Message())
		}
	}
	if quit {
		headline, reason, adv = "Stopped before the whole setup was applied.", "", advice{}
	}
	lines := []string{}
	if reason != "" {
		lines = append(lines, hideAddresses(reason), "")
	}
	if len(res.Changes) > 0 {
		lines = append(lines, "Applied:")
		for _, ch := range res.Changes {
			lines = append(lines, "  "+ch.text())
		}
	}
	lines = append(lines, "Not applied:")
	for _, ch := range res.NotApplied {
		lines = append(lines, "  "+ch.text())
	}
	// Without the daemon's answer, the request may have been carried out all the same.
	unsure := status.Code(err) == codes.DeadlineExceeded || (status.Code(err) == codes.Unavailable && strings.Contains(err.Error(), "connection error"))
	failure := &userError{headline: headline, details: strings.Join(lines, "\n"), advice: adv, cause: err}
	switch {
	case unsure:
		failure.note = "The daemon didn't answer, so the first of these may be applied after all. Apply the file again: what is in place already is skipped."
		return coded(exitSetupPartial, failure)
	case len(res.Changes) == 0:
		failure.note = "Nothing was changed."
		return failure
	case quit:
		failure.note = "Apply the file again to do the rest."
		return coded(130, failure)
	}
	failure.note = "Apply the file again once this is solved: what is in place already is skipped."
	return coded(exitSetupPartial, failure)
}
