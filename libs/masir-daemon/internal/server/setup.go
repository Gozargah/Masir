package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/rulecheck"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/setup"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
	"github.com/Gozargah/Masir/libs/masir-daemon/ports"
	"github.com/Gozargah/Masir/libs/masir-daemon/setupfile"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// setupJournal is where the files a setup replaces are kept until all of them are saved.
const setupJournal = "apply-undo.json"

// renderedConfig is the copy of what Xray runs, for people to read.
const renderedConfig = "xray.json"

// setupTries is how often a setup is planned again because what it changes was changed
// meanwhile, by a refresh in the background or another client.
const setupTries = 3

// ApplySetup is one change, however much is in the file. What needs the network is
// downloaded before it, without holding anything up, and a download that fails ends it: a
// setup with a subscription missing is half a setup. The change itself goes through
// changeWith, so it is saved only once Xray runs it.
func (s *Server) ApplySetup(ctx context.Context, req *pb.ApplySetupRequest) (*pb.ApplySetupResponse, error) {
	ctx, cancel := s.stoppingContext(ctx)
	defer cancel()
	f, err := setupfile.Parse(req.Setup)
	if err != nil {
		var problems setupfile.Problems
		if !errors.As(err, &problems) {
			problems = setupfile.Problems{err.Error()}
		}
		return nil, setupInvalid(problems)
	}
	if !req.DryRun { // before downloading anything
		s.mu.Lock()
		err := s.setupMustWaitLocked()
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	want, problems := func() (*setup.Want, []string) {
		ctx, cancel := context.WithTimeout(ctx, linkTimeout)
		defer cancel()
		return setup.Read(ctx, f, s.checkLocalConfig)
	}()
	if err := ctx.Err(); err != nil {
		return nil, toStatus(err)
	}
	if len(problems) > 0 {
		return nil, setupInvalid(problems)
	}

	fetched := map[string]*subs.Fetched{}
	for try := 1; ; {
		plan, unreadable, err := s.changeToSetup(ctx, want, req, fetched)
		if errors.Is(err, subs.ErrChanged) && try < setupTries && ctx.Err() == nil {
			try++
			continue
		}
		if err != nil {
			return nil, toStatus(err)
		}
		if len(plan.Fetch) == 0 {
			res := &pb.ApplySetupResponse{Changes: toPBChanges(plan.Changes), NotInSetup: toPBChanges(plan.Kept), UnreadableSubscriptions: uint32(unreadable)}
			if len(plan.Changes) > 0 && !req.DryRun {
				s.refreshSubscriptionCounts()
				s.changes.notify()
				s.Log("info", fmt.Sprintf("setup applied: %d change(s)", len(plan.Changes)))
			}
			return res, nil
		}
		if err := s.fetchForSetup(ctx, plan.Fetch, fetched); err != nil {
			return nil, err
		}
	}
}

// setupMustWaitLocked refuses a setup while the tunnel is on trial. The person is finding out
// whether they still reach this machine with what runs now, and another server or other rules
// would change the answer. A trial that starts later finds the setup in place, or waits for it.
// Expects s.mu held.
func (s *Server) setupMustWaitLocked() error {
	if s.trial == nil {
		return nil
	}
	return setupError(codes.FailedPrecondition, "TUNNEL_ON_TRIAL", "the tunnel is on trial and waits to be confirmed", nil)
}

// changeToSetup plans want and, unless that needs a download first or it is a dry run,
// makes it so.
func (s *Server) changeToSetup(ctx context.Context, want *setup.Want, req *pb.ApplySetupRequest, fetched map[string]*subs.Fetched) (plan *setup.Plan, unreadable int, err error) {
	var (
		draft     *subs.Draft
		planned   bool // and nothing more to do
		conflict  error
		halfSaved bool
		wasIdle   bool
		problems  []rulecheck.Problem
		suspended map[string]bool
	)
	stop := status.Error(codes.Aborted, "planned")
	err = s.changeWith(ctx, "", func(st *store.State) error {
		if !req.DryRun {
			if err := s.setupMustWaitLocked(); err != nil {
				return err
			}
		}
		var err error
		if draft, err = s.subs.Draft(); err != nil {
			return err
		}
		unreadable = draft.Unreadable()
		plan = setup.Make(setup.Input{Want: want, Saved: *st, Subs: draft, Fetched: fetched, Prune: req.Prune, Geo: s.geoData()})
		if len(plan.Problems) > 0 {
			return setupInvalid(plan.Problems)
		}
		if len(plan.Fetch) > 0 || len(plan.Changes) == 0 {
			planned = true
			return stop
		}
		if plan.State.Settings.AlwaysOnProxy && !st.Settings.AlwaysOnProxy {
			wasIdle = s.idle.Swap(false) // "proxy now", as in UpdateSettings
		}
		old := *st
		*st, s.draft = plan.State, draft
		if err := s.checkSetupLocked(old, *st); err != nil {
			return err
		}
		if req.DryRun {
			planned = true
			return stop
		}
		return nil
	}, changeHooks{
		begin: func() { problems, suspended = s.ruleProblems, s.suspended },
		abort: func() {
			s.draft = nil
			s.ruleProblems, s.suspended = problems, suspended
			if wasIdle {
				wasIdle = false
				s.idle.Store(true)
			}
		},
		save: func(prev, next store.State) error {
			files, err := store.Diff(s.dir, prev, next)
			if err == nil {
				err = s.subs.Commit(draft, filepath.Join(s.dir, setupJournal), files)
			}
			if errors.Is(err, subs.ErrChanged) {
				conflict = err
			}
			halfSaved = errors.Is(err, userfs.ErrNotUndone)
			return err
		},
		commit: func(st store.State) {
			s.draft = nil
			s.subs.SetInterval(time.Duration(st.Settings.SubIntervalMinutes) * time.Minute)
			if slices.ContainsFunc(plan.Changes, func(c setup.Change) bool { return c.Kind == "setting" && c.Name == "analytics" }) {
				s.setAnalyticsLocked(st, "setup")
			}
		},
	})
	switch {
	case planned:
		return plan, unreadable, nil
	case conflict != nil:
		return nil, 0, conflict
	case halfSaved: // what runs is as before, and so is what a restart loads
		return nil, 0, setupError(codes.Internal, "SETUP_NOT_UNDONE", status.Convert(err).Message(), nil)
	}
	return plan, unreadable, err
}

// checkSetupLocked finds what would make next fail without touching what runs, so a dry run
// says so too, and a setup for a machine where masir is off isn't saved only to fail when
// it is turned on. Expects s.mu held, and s.draft set.
func (s *Server) checkSetupLocked(old, next store.State) error {
	runs := next.Settings.XrayRuns() && !s.idle.Load()
	broken := rulecheck.Check(rulesInEffect(next), s.geoData())
	if runs && len(broken) > 0 {
		return rulesBroken(broken, "")
	}
	if err := s.checkStartLocked(next, broken); err != nil {
		if runs {
			return err
		}
		// Nothing runs it now, so what was here already isn't held against the file.
		draft := s.draft
		s.draft = nil
		before := s.checkStartLocked(old, rulecheck.Check(rulesInEffect(old), s.geoData()))
		s.draft = draft
		if before == nil {
			return err
		}
	}
	if !runs {
		return nil
	}
	var held store.State
	if s.xray.Running() {
		held = old
	}
	if err := ports.BusyNew(held, next); err != nil {
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return nil
}

// checkStartLocked builds what turning masir on would run.
func (s *Server) checkStartLocked(st store.State, broken []rulecheck.Problem) error {
	active, err := s.activeServer()
	if err != nil {
		return status.Error(codes.Internal, "read selection: "+err.Error())
	}
	skip := map[string]bool{}
	for _, p := range broken {
		skip[p.Tag] = true
	}
	st.Settings.Power = true
	tun, tunName := st.Settings.Tun && s.id.Privileged, ""
	if tun {
		tunName = s.tunName()
	}
	_, _, err = s.composeLocked(st, active, skip, true, tunName, tun)
	return err
}

// fetchForSetup downloads the subscriptions in wanted, address to name, into fetched.
func (s *Server) fetchForSetup(ctx context.Context, wanted map[string]string, fetched map[string]*subs.Fetched) error {
	type result struct {
		url, name string
		got       *subs.Fetched
		err       error
	}
	var all []*result
	for _, url := range slices.Sorted(maps.Keys(wanted)) {
		all = append(all, &result{url: url, name: wanted[url]})
	}
	var wg sync.WaitGroup
	for _, r := range all {
		wg.Go(func() { r.got, r.err = s.subs.Fetch(ctx, r.url) })
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return toStatus(err)
	}
	slices.SortStableFunc(all, func(a, b *result) int { return cmp.Compare(a.name, b.name) })
	var failed []*errdetails.BadRequest_FieldViolation
	var names []string
	for _, r := range all {
		if r.err != nil {
			names = append(names, r.name)
			failed = append(failed, &errdetails.BadRequest_FieldViolation{Field: r.name, Description: r.err.Error()})
		}
		fetched[r.url] = r.got
	}
	if len(failed) > 0 {
		return setupError(codes.Unavailable, "SETUP_FETCH_FAILED", "couldn't download "+strings.Join(names, ", "), failed)
	}
	return nil
}

func setupInvalid(problems []string) error {
	all := make([]*errdetails.BadRequest_FieldViolation, len(problems))
	for i, p := range problems {
		all[i] = &errdetails.BadRequest_FieldViolation{Description: p}
	}
	return setupError(codes.InvalidArgument, "SETUP_INVALID", "this setup can't be applied: "+problems[0], all)
}

// setupError bounds what it says: an error travels in the headers of a response.
func setupError(code codes.Code, reason, msg string, all []*errdetails.BadRequest_FieldViolation) error {
	const most, longest = 50, 1000
	if more := len(all) - most; more > 0 {
		all = append(all[:most:most], &errdetails.BadRequest_FieldViolation{Description: fmt.Sprintf("and %d more", more)})
	}
	short := func(s string) string {
		if r := []rune(strings.ToValidUTF8(s, "")); len(r) > longest {
			return string(r[:longest]) + "…"
		}
		return strings.ToValidUTF8(s, "")
	}
	for _, v := range all {
		v.Field, v.Description = short(v.Field), short(v.Description)
	}
	st := status.New(code, short(msg))
	if d, err := st.WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: reason}, &errdetails.BadRequest{FieldViolations: all}); err == nil {
		return d.Err()
	}
	return st.Err()
}

func toPBChanges(changes []setup.Change) []*pb.SetupChange {
	out := make([]*pb.SetupChange, len(changes))
	for i, c := range changes {
		out[i] = &pb.SetupChange{Op: c.Op, Kind: c.Kind, Name: c.Name, Detail: c.Detail}
	}
	return out
}
