package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-daemon/setupfile"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// applyTimeout leaves the daemon time for each subscription: directly, then through the
// proxy, and once more for a server that one doesn't have yet.
const applyTimeout = 3 * time.Minute

// applyNotice is when apply says that it is still at work: by then the providers have
// answered or the daemon has given them up. A variable for tests.
var applyNotice = 2 * limits.Action

// applyResult is what apply did, for --json.
type applyResult struct {
	Changed   bool          `json:"changed"` // with dryRun: would change
	DryRun    bool          `json:"dryRun"`
	Changes   []setupChange `json:"changes"`
	NotInFile []setupChange `json:"notInFile"` // here, and left alone
}

type setupChange struct {
	Op     string `json:"op,omitempty"` // add, change or remove
	Kind   string `json:"kind"`
	Name   string `json:"name,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// cmdApply hands the file to the daemon, which checks it and applies all of it or nothing.
func cmdApply(a args) error {
	raw, err := readSetup(a.arg(0), os.Stdin)
	if err != nil {
		return err
	}
	dry, prune, asJSON := a.boolean("dry-run", false), a.boolean("prune", false), a.boolean("json", false)
	c, err := daemon()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(appCtx, applyTimeout)
	defer cancel()
	sp := &ui.Spinner{}
	if !asJSON { // a provider can take a while to answer
		sp = ui.Spin("Checking the setup")
	}
	notice := time.AfterFunc(applyNotice, func() {
		text := "Still applying the setup"
		if dry {
			text = "Still checking the setup"
		}
		switch {
		case asJSON:
		case ui.Animated():
			sp.Message(text)
		default: // such a spinner shows only the outcome
			fmt.Fprintln(os.Stderr, text+"…")
		}
	})
	res, err := c.ApplySetup(ctx, &pb.ApplySetupRequest{Setup: raw, DryRun: dry, Prune: prune})
	notice.Stop()
	sp.Clear()
	if err != nil {
		return applyFailure(err, dry)
	}

	if n := int(res.UnreadableSubscriptions); n > 0 {
		fmt.Fprintf(os.Stderr, "warning: the daemon can't read %s, so one the file has may be added again. `masir logs` says which.\n", counted(n, "saved subscription"))
	}
	out := applyResult{Changed: len(res.Changes) > 0, DryRun: dry, Changes: setupChanges(res.Changes), NotInFile: setupChanges(res.NotInSetup)}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(out); err != nil {
			return err
		}
	} else {
		showApplied(out, prune)
	}
	if out.Changed && a.boolean("exit-code", false) {
		exitStatus = exitSetupChanged
	}
	return nil
}

func setupChanges(changes []*pb.SetupChange) []setupChange {
	out := make([]setupChange, len(changes))
	for i, c := range changes {
		out[i] = setupChange{Op: c.Op, Kind: c.Kind, Name: c.Name, Detail: c.Detail}
	}
	return out
}

func showApplied(res applyResult, prune bool) {
	mark := map[string]string{"add": ui.Green("+"), "change": ui.Yellow("~"), "remove": ui.Red("-")}
	for _, ch := range res.Changes {
		fmt.Println(mark[ch.Op] + " " + ui.Visual(ch.text()))
	}
	if len(res.NotInFile) > 0 {
		if prune {
			fmt.Println("\nNot in the file, and kept all the same:")
		} else {
			fmt.Println("\nNot in the file, and left as they are (--prune removes them):")
		}
		for _, ch := range res.NotInFile {
			fmt.Println("  " + ui.Visual(ch.text()))
		}
	}
	switch n := len(res.Changes); {
	case n == 0:
		ui.Success("Nothing to change: masir already matches the file.")
	case res.DryRun:
		ui.Info(fmt.Sprintf("%s would be made. Nothing was changed.", counted(n, "change")))
	default:
		ui.Success(fmt.Sprintf("The setup is in place: %s.", counted(n, "change")))
		if st, err := currentStatus(); err == nil && !st.GetSettings().GetPower() {
			ui.Info("masir is off. `masir connect` turns it on.")
		}
	}
}

// text is one difference on a line: rule "ads": goes to block.
func (ch setupChange) text() string {
	s := ch.Kind
	if ch.Kind == "setting" {
		s += " " + ch.Name
	} else if ch.Name != "" {
		s += " " + strconv.Quote(ch.Name)
	}
	if ch.Detail != "" {
		s += ": " + ch.Detail
	}
	return s
}

const maxProblems = 20

// applyFailure says why nothing was changed, with an exit code that tells a script whether
// to correct the file or to try again.
func applyFailure(err error, dry bool) error {
	if cancelled(err) {
		return err
	}
	var problems []*errdetails.BadRequest_FieldViolation
	for _, d := range status.Convert(err).Details() {
		if bad, ok := d.(*errdetails.BadRequest); ok {
			problems = bad.FieldViolations
		}
	}
	show := func(text func(*errdetails.BadRequest_FieldViolation) string) string {
		var lines []string
		for _, p := range problems {
			lines = append(lines, hideAddresses(text(p)))
		}
		if more := len(lines) - maxProblems; more > 0 {
			lines = append(lines[:maxProblems], fmt.Sprintf("and %d more", more))
		}
		return strings.Join(lines, "\n")
	}
	const unchanged = "Nothing was changed."
	switch errorReason(err) {
	case "SETUP_INVALID":
		return coded(exitInvalidSetup, &userError{headline: "This setup can't be applied.", note: unchanged, cause: err,
			details: show(func(p *errdetails.BadRequest_FieldViolation) string { return p.Description })})
	case "SETUP_FETCH_FAILED":
		return coded(exitSetupFetch, &userError{headline: "Couldn't download every subscription the setup needs.", cause: err,
			details: show(func(p *errdetails.BadRequest_FieldViolation) string {
				return fmt.Sprintf("%q: %s", p.Field, failure.RefreshHint(errors.New(p.Description), false))
			}),
			note: unchanged + " Apply the file again once they can be reached."})
	case "TUNNEL_ON_TRIAL":
		return &userError{headline: "The tunnel was just turned on from a remote session and waits to be confirmed, so masir changes nothing else now.", cause: err,
			advice: advice{"Confirm it there, or wait until it turns off by itself. Then apply the file again.", nil}, note: unchanged}
	case "SETUP_NOT_UNDONE":
		return &userError{headline: "Couldn't save the setup, and couldn't put every file back.", cause: err,
			details: hideAddresses(sentence(status.Convert(err).Message())),
			advice:  advice{"What runs is as before. A daemon that starts puts the files back first:", []string{"masir daemon restart"}}}
	}

	code := status.Code(err)
	lost := code == codes.DeadlineExceeded || (code == codes.Unavailable && strings.Contains(err.Error(), "connection error"))
	if lost && !dry {
		// The daemon works on: a setup is applied whole or not at all, but which isn't known.
		return &userError{headline: "The daemon didn't answer, so the setup may be applied or not. Either way it isn't half done.", cause: err,
			advice: advice{"Apply the file again. What is in place already is skipped.", nil}}
	}
	reason, adv := describe(err)
	refused := code == codes.InvalidArgument || code == codes.FailedPrecondition || code == codes.Aborted
	if own := errorReason(err) != ""; !own && (refused || (code == codes.Internal && failure.Hint(err, "") == "")) {
		reason = sentence(status.Convert(err).Message()) // the daemon's own words say what to correct
	}
	if code == codes.Unimplemented {
		return &userError{headline: "The masir daemon that is running is older than this masir, and can't apply a setup.", advice: adv, note: unchanged, cause: err}
	}
	return &userError{headline: "Couldn't apply the setup.", details: hideAddresses(reason), advice: adv, note: unchanged, cause: err}
}

// readSetup reads the file, or stdin for "-". What it holds is for the daemon to judge.
func readSetup(from string, stdin io.Reader) ([]byte, error) {
	in := stdin
	if from != "-" {
		f, err := os.Open(from)
		if err != nil {
			return nil, fail("can't read the setup: %v", err)
		}
		defer f.Close()
		in = f
	}
	raw, err := io.ReadAll(io.LimitReader(in, setupfile.MaxSize+1))
	if err != nil {
		return nil, fail("can't read the setup: %v", err)
	}
	if len(raw) > setupfile.MaxSize {
		return nil, coded(exitInvalidSetup, &userError{headline: "This setup can't be applied.", details: "It is far larger than a setup can be.", note: "Nothing was changed."})
	}
	return slices.Clip(raw), nil
}
