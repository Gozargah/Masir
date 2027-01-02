package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func parseUpdateChannel(s string) (pb.UpdateChannel, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED, nil
	case "stable":
		return pb.UpdateChannel_UPDATE_CHANNEL_STABLE, nil
	case "beta":
		return pb.UpdateChannel_UPDATE_CHANNEL_BETA, nil
	default:
		return pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED, fail("update channel must be stable or beta, not %q", s)
	}
}

// updateCheckWait is how long a check may take: the daemon ends its own a little earlier and
// says why. Tests shorten it.
var updateCheckWait = limits.Action + limits.Grace

// cmdUpdate updates masir: the daemon installs the new release over its own binary,
// then this CLI updates itself too if it's a different copy (the root service keeps
// its own).
func cmdUpdate(a args) error {
	ch, err := parseUpdateChannel(a.str("channel"))
	if err != nil {
		return err
	}
	asJSON := a.boolean("json", false)
	if asJSON && !a.boolean("check", false) {
		return fail("--json prints what --check finds; it can't be used to install an update")
	}
	var sp *ui.Spinner // it draws on stdout, which is the document's in JSON mode
	if !asJSON {
		sp = ui.Spin("Checking for updates")
	}
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.CheckUpdateResponse, error) {
		ctx, cancel := context.WithTimeout(ctx, updateCheckWait)
		defer cancel()
		return c.CheckUpdate(ctx, &pb.CheckUpdateRequest{Force: true, Channel: ch})
	})
	if err != nil {
		if status.Code(err) == codes.DeadlineExceeded { // a daemon without a limit of its own
			err = &userError{headline: "Try again later.", cause: err}
		}
		if why := githubRefusal(err); why != "" {
			err = &userError{headline: why, cause: err}
		}
		if asJSON {
			return err
		}
		failWith(sp, "Couldn't check for updates: ", err)
		return errReported
	}
	rel := res.Release
	if asJSON {
		return printUpdateCheck(rel)
	}
	force := a.boolean("force", false)
	warnOldDaemonChannel := func() {
		if ch != pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED && rel.GetChannel() != ch {
			ui.Warn("The running daemon predates update channels and checked its default channel.")
		}
	}
	switch {
	case rel.Available:
		sp.Stop(fmt.Sprintf("masir %s is available %s", ui.Green(rel.LatestVersion), ui.Dim("(you have "+rel.CurrentVersion+")")))
		ui.Message(ui.Dim(rel.Url))
	case !force:
		if releaseNewer(rel.CurrentVersion, version) {
			sp.Stop(fmt.Sprintf("The masir %s daemon is up to date; this command line is %s.", rel.CurrentVersion, version))
			warnOldDaemonChannel()
			if a.boolean("check", false) {
				ui.Info("For a standalone copy, run `masir update`; if the Masir app supplies this command, update the app.")
				return nil
			}
			if !service.Installed() {
				ui.Warn("This copy is still older; run `masir update --force` to update it.")
				return nil
			}
			dst, err := self()
			if err != nil {
				return err
			}
			return syncSelfFromService(service.BinaryPath(), dst, rel.CurrentVersion)
		}
		sp.Stop(fmt.Sprintf("masir %s is the latest version.", rel.CurrentVersion))
		warnOldDaemonChannel()
		if isDevVersion(rel.CurrentVersion) {
			ui.Info(fmt.Sprintf("This is a development build; `masir update --force` installs %s.", rel.LatestVersion))
		}
		return nil
	default:
		sp.Stop(fmt.Sprintf("Reinstalling masir %s.", rel.LatestVersion))
	}
	warnOldDaemonChannel()
	if a.boolean("check", false) {
		return nil
	}
	if containedFn() {
		return advised("This masir is part of a container image, which an update from inside doesn't change.",
			"Build the image with the new release, or pull a newer one, then create the container again.")
	}
	if rel.Available && !a.boolean("yes", false) {
		if !ui.Interactive() {
			return fail("pass --yes to install %s without a terminal", rel.LatestVersion)
		}
		ok, err := ui.Confirm(fmt.Sprintf("Install masir %s now? The proxy restarts for a moment.", rel.LatestVersion), true)
		if err != nil || !ok {
			return err
		}
	}
	if err := ensureCanUpdate(pb.UpdateTarget_UPDATE_TARGET_MASIR, "masir update"); err != nil {
		return err
	}
	installCh := ch
	if installCh == pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED {
		switch rel.GetChannel() {
		case pb.UpdateChannel_UPDATE_CHANNEL_STABLE, pb.UpdateChannel_UPDATE_CHANNEL_BETA:
			installCh = rel.GetChannel()
		}
	}
	if err := startUpdate(pb.UpdateTarget_UPDATE_TARGET_MASIR, force, false, installCh); err != nil {
		return err
	}
	return watchUpdate(pb.UpdateTarget_UPDATE_TARGET_MASIR)
}

// printUpdateCheck renders `update --check --json`. Release tags start with a v and versions
// don't, so it is dropped: a script can compare the two. The channel is the one the daemon
// answered for, and empty when the daemon is too old to say. current is the daemon's
// version, which is what a release is compared with; cli is this command's own, which is
// older when a standalone copy was left behind by an update of the service.
func printUpdateCheck(rel *pb.ReleaseInfo) error {
	channel := ""
	switch rel.GetChannel() {
	case pb.UpdateChannel_UPDATE_CHANNEL_STABLE:
		channel = "stable"
	case pb.UpdateChannel_UPDATE_CHANNEL_BETA:
		channel = "beta"
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Current   string `json:"current"`
		Latest    string `json:"latest"`
		Available bool   `json:"available"`
		Channel   string `json:"channel"`
		CLI       string `json:"cli"`
	}{strings.TrimPrefix(rel.GetCurrentVersion(), "v"), strings.TrimPrefix(rel.GetLatestVersion(), "v"), rel.GetAvailable(), channel, strings.TrimPrefix(version, "v")})
}

// githubRefusal says why GitHub didn't give an answer to a check it received, or "" when
// the failure is another one. The general advice for these statuses is about subscriptions.
func githubRefusal(err error) string {
	if errorReason(err) == "release_not_found" {
		return "GitHub has no masir release to offer."
	}
	if errorReason(err) == "release_rate_limited" {
		// Without an account it allows some requests an hour for each address, which a proxy shares.
		return "GitHub is answering too many requests from this network. Try again in an hour."
	}
	msg := err.Error()
	for _, code := range []string{"401", "403", "451"} {
		if strings.Contains(msg, "GitHub answered "+code) {
			return "GitHub refused the request (" + code + "). Something on this network may be blocking it."
		}
	}
	return ""
}

func releaseNewer(candidate, current string) bool {
	candidate = "v" + strings.TrimPrefix(candidate, "v")
	current = "v" + strings.TrimPrefix(current, "v")
	return semver.IsValid(candidate) && semver.IsValid(current) && semver.Compare(candidate, current) > 0
}

var selfUpdateDir = paths.ConfigDir

// syncSelfFromService repairs a standalone CLI after another updater has already
// updated the daemon. Probe and install one private snapshot, so a service update
// or rollback cannot change the source while we wait for elevation.
func syncSelfFromService(src, dst, daemonVersion string) error {
	base, err := selfUpdateDir()
	var stage string
	if err == nil {
		stage, err = os.MkdirTemp(base, ".cli-update-")
	}
	if err != nil {
		ui.Warn("Couldn't prepare a service copy; run `masir update --force` to update this copy.")
		return nil
	}
	keepSource := false
	defer func() {
		if !keepSource {
			os.RemoveAll(stage)
		}
	}()
	name := "masir"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	snapshot := filepath.Join(stage, name)
	if err := copyFile(src, snapshot, 0o500); err != nil {
		ui.Warn("Couldn't read the service binary; run `masir update --force` to update this copy.")
		return nil
	}
	ctx, cancel := context.WithTimeout(appCtx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, snapshot, "--version").Output()
	if appCtx.Err() != nil {
		return appCtx.Err()
	}
	fields := strings.Fields(string(out))
	if err != nil || len(fields) != 3 || fields[0] != "masir" || fields[1] != "version" ||
		strings.TrimPrefix(fields[2], "v") != strings.TrimPrefix(daemonVersion, "v") || !releaseNewer(fields[2], version) {
		ui.Warn("Couldn't confirm a newer service binary; run `masir update --force` to update this copy.")
		return nil
	}
	keepSource, err = installSelf(snapshot, dst, &pb.UpdateJob{Version: fields[2]})
	return err
}

var (
	writableDirFn      = writableDir
	ensurePrivilegedFn = ensurePrivileged
)

// writableDir reports whether this user may create a file in dir.
func writableDir(dir string) bool {
	f, err := os.CreateTemp(dir, ".masir-write-*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

// ensureCanUpdate finds out before a download whether the daemon may replace its files.
// Without a service it runs as the person, who may not write where masir is installed, as
// in /usr/local/bin. Then the daemon needs root for the session, as it does for TUN.
func ensureCanUpdate(target pb.UpdateTarget, retry string) error {
	st, err := currentStatus()
	if err != nil {
		return err
	}
	if st.Privileged {
		return nil
	}
	dirs := []string{st.GeoDir}
	if bin, err := self(); err == nil && target == pb.UpdateTarget_UPDATE_TARGET_MASIR {
		dirs = append(dirs, filepath.Dir(bin))
	}
	i := slices.IndexFunc(dirs, func(d string) bool {
		return d != "" && !insideAppBundle(filepath.Join(d, "masir")) && !writableDirFn(d)
	})
	if i < 0 {
		return nil
	}
	why := fmt.Sprintf("masir is installed in %s, which belongs to %s.", dirs[i], privilegeOwner)
	if containedFn() {
		return advised(why, "In a container, update the image instead.")
	}
	if !interactiveFn() && !canElevateSilentlyFn() {
		return advised(why, "Update from a terminal, where masir can ask for permission:", retry)
	}
	if set := st.GetSettings(); set.GetPower() && set.GetTun() && !st.TunRunning {
		// The person's own choice, which this daemon had no right to follow. Say so first.
		const tun = "TUN mode, which you left on, starts with it."
		if canElevateSilentlyFn() { // nothing will be asked, so the reason isn't shown
			ui.Info("The daemon goes on with " + privilegeName + " for this update. " + tun)
		} else {
			why += "\n" + tun
		}
	}
	return ensurePrivilegedFn(why)
}

func cmdUpdateGeo(a args) error {
	if err := ensureCanUpdate(pb.UpdateTarget_UPDATE_TARGET_GEO, "masir update geo"); err != nil {
		return err
	}
	if err := startUpdate(pb.UpdateTarget_UPDATE_TARGET_GEO, a.boolean("force", false), a.boolean("disable-broken-rules", false), pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED); err != nil {
		return err
	}
	return watchUpdate(pb.UpdateTarget_UPDATE_TARGET_GEO)
}

func startUpdate(target pb.UpdateTarget, force, disableBroken bool, channel pb.UpdateChannel) error {
	client, _ := self()
	_, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.StartUpdateResponse, error) {
		return c.StartUpdate(ctx, &pb.StartUpdateRequest{
			Target:             target,
			Force:              force,
			ClientBinary:       client,
			Trigger:            "user",
			DisableBrokenRules: disableBroken,
			Channel:            channel,
		})
	})
	return err
}

// blockedGeoUpdate is what the user sees when the daemon found that the new geo data can't
// build some enabled rules, and so installed nothing. Whether to turn those rules off is
// the user's call; with no terminal to ask, the flag says it ahead of time.
func blockedGeoUpdate(job *pb.UpdateJob) error {
	if !ui.Interactive() {
		printFailure(fmt.Sprintf("The new geo data wasn't installed: it can't build %s.", ofYourRules(len(job.BlockedRules))),
			problemText(job.BlockedRules),
			advice{"Fix or remove those rules, or turn them off and install anyway:", []string{"masir rules check", "masir update geo --disable-broken-rules"}},
			"The current geo data is unchanged.")
		return errReported
	}
	ui.Note(problemText(job.BlockedRules), ui.Yellow("▲ Rules the new geo data can't build"))
	ok, err := ui.Confirm("Turn these rules off and install the new geo data? (They stay saved; the current data stays if you say no.)", false)
	if err != nil {
		return err
	}
	if !ok {
		ui.Info("Kept the current geo data. Fix or remove those rules (`masir rules edit`), then run `masir update geo` again.")
		return nil
	}
	if err := startUpdate(pb.UpdateTarget_UPDATE_TARGET_GEO, false, true, pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED); err != nil {
		return err
	}
	return watchUpdate(pb.UpdateTarget_UPDATE_TARGET_GEO)
}

func cmdUpdatePause(a args) error {
	target, err := updateTarget(a, "pause")
	if err != nil {
		return err
	}
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.PauseUpdateResponse, error) {
		return c.PauseUpdate(ctx, &pb.PauseUpdateRequest{Target: target})
	})
	if err != nil {
		return err
	}
	ui.Success(fmt.Sprintf("Paused the %s update at %s. `masir update resume` continues it.", updateWord(target), progressText(res.Job)))
	return nil
}

func cmdUpdateResume(a args) error {
	target, err := updateTarget(a, "resume")
	if err != nil {
		return err
	}
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.ResumeUpdateResponse, error) {
		return c.ResumeUpdate(ctx, &pb.ResumeUpdateRequest{Target: target})
	}); err != nil {
		return err
	}
	return watchUpdate(target)
}

func cmdUpdateStop(a args) error {
	target, err := updateTarget(a, "stop")
	if err != nil {
		return err
	}
	if _, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.StopUpdateResponse, error) {
		return c.StopUpdate(ctx, &pb.StopUpdateRequest{Target: target})
	}); err != nil {
		return err
	}
	ui.Success(fmt.Sprintf("Stopped the %s update and deleted what it downloaded.", updateWord(target)))
	return nil
}

// cmdUpdateStatus shows each update job, and follows one that's running.
func cmdUpdateStatus(a args) error {
	targets := []pb.UpdateTarget{pb.UpdateTarget_UPDATE_TARGET_MASIR, pb.UpdateTarget_UPDATE_TARGET_GEO}
	if a.arg(0) != "" {
		t, err := parseTarget(a.arg(0))
		if err != nil {
			return err
		}
		targets = []pb.UpdateTarget{t}
	}
	for _, t := range targets {
		if err := watchStatusTarget(t); err != nil {
			return err
		}
	}
	return nil
}

func watchStatusTarget(t pb.UpdateTarget) error {
	c, err := daemon()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(appCtx)
	defer cancel()
	stream, err := c.WatchUpdate(ctx, &pb.WatchUpdateRequest{Target: t})
	if err != nil {
		return err
	}
	res, err := stream.Recv()
	if err != nil {
		if appCtx.Err() != nil {
			return appCtx.Err()
		}
		if errors.Is(err, io.EOF) {
			return errors.New("the daemon closed the update stream without reporting the job")
		}
		return err
	}
	switch res.Job.State {
	case pb.UpdateState_UPDATE_STATE_DOWNLOADING, pb.UpdateState_UPDATE_STATE_CHECKING,
		pb.UpdateState_UPDATE_STATE_VERIFYING, pb.UpdateState_UPDATE_STATE_INSTALLING:
		return followUpdateStream(t, stream, res.Job)
	default:
		cancel()
		ui.Info(fmt.Sprintf("%s: %s", capitalize(updateWord(t)), jobSummary(res.Job)))
		return nil
	}
}

// updateTarget is the target a control command names, or the only job in progress.
func updateTarget(a args, verb string) (pb.UpdateTarget, error) {
	if a.arg(0) != "" {
		return parseTarget(a.arg(0))
	}
	var active []pb.UpdateTarget
	for _, t := range []pb.UpdateTarget{pb.UpdateTarget_UPDATE_TARGET_MASIR, pb.UpdateTarget_UPDATE_TARGET_GEO} {
		job, err := currentJob(t)
		if err != nil {
			return 0, err
		}
		if inProgress(job.State) {
			active = append(active, t)
		}
	}
	switch len(active) {
	case 0:
		return 0, fail("no update is in progress")
	case 1:
		return active[0], nil
	}
	return 0, fail("both masir and geo data are updating; say which: masir update %s masir|geo", verb)
}

func parseTarget(s string) (pb.UpdateTarget, error) {
	switch strings.ToLower(s) {
	case "masir", "app":
		return pb.UpdateTarget_UPDATE_TARGET_MASIR, nil
	case "geo", "geodata":
		return pb.UpdateTarget_UPDATE_TARGET_GEO, nil
	}
	return 0, fail("%q isn't masir or geo", s)
}

// currentJob reads a job's state: WatchUpdate sends it first.
func currentJob(t pb.UpdateTarget) (*pb.UpdateJob, error) {
	c, err := daemon()
	if err != nil {
		return nil, err
	}
	ctx, cancel := rpc()
	defer cancel()
	stream, err := c.WatchUpdate(ctx, &pb.WatchUpdateRequest{Target: t})
	if err != nil {
		return nil, err
	}
	res, err := stream.Recv()
	if err != nil {
		return nil, err
	}
	return res.Job, nil
}

func inProgress(s pb.UpdateState) bool {
	switch s {
	case pb.UpdateState_UPDATE_STATE_CHECKING, pb.UpdateState_UPDATE_STATE_DOWNLOADING, pb.UpdateState_UPDATE_STATE_PAUSED,
		pb.UpdateState_UPDATE_STATE_VERIFYING, pb.UpdateState_UPDATE_STATE_INSTALLING:
		return true
	}
	return false
}

// watchUpdate follows a job with a spinner until it ends. Ctrl-C only stops watching:
// the job carries on in the daemon.
func watchUpdate(target pb.UpdateTarget) error {
	c, err := daemon()
	if err != nil {
		return err
	}
	stream, err := c.WatchUpdate(appCtx, &pb.WatchUpdateRequest{Target: target})
	if err != nil {
		return err
	}
	return followUpdateStream(target, stream, nil)
}

func followUpdateStream(target pb.UpdateTarget, stream pb.DaemonService_WatchUpdateClient, initial *pb.UpdateJob) error {
	pr := ui.NewProgress("Starting the " + updateWord(target) + " update")
	job := initial
	applyJob := func(j *pb.UpdateJob) {
		switch j.State {
		case pb.UpdateState_UPDATE_STATE_DOWNLOADING:
			pr.SetLabel("Downloading " + j.File)
			pr.Set(j.BytesDone, j.BytesTotal)
		case pb.UpdateState_UPDATE_STATE_CHECKING, pb.UpdateState_UPDATE_STATE_VERIFYING, pb.UpdateState_UPDATE_STATE_INSTALLING:
			pr.SetLabel(stateText(j))
			pr.Set(0, 0)
		default:
			pr.SetLabel(stateText(j))
		}
	}
	if job != nil {
		applyJob(job)
	}
	for {
		res, err := stream.Recv()
		if err != nil {
			if appCtx.Err() != nil {
				pr.Stop("Stopped watching. The update goes on in the background: `masir update status` follows it, `masir update pause` or `stop` controls it.")
				return nil
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if job != nil && job.State == pb.UpdateState_UPDATE_STATE_RESTARTING {
				break // the daemon went away to restart, as expected
			}
			failWith(pr, "", err)
			return errReported
		}
		job = res.Job
		applyJob(job)
	}
	if job == nil {
		pr.Fail("the daemon didn't report the update")
		return errReported
	}

	switch job.State {
	case pb.UpdateState_UPDATE_STATE_DONE:
		if target == pb.UpdateTarget_UPDATE_TARGET_GEO {
			pr.Stop(fmt.Sprintf("Geo data updated to %s; Xray is using it now.", job.Version))
		} else {
			pr.Stop("Update installed.")
		}
	case pb.UpdateState_UPDATE_STATE_UP_TO_DATE:
		if target == pb.UpdateTarget_UPDATE_TARGET_GEO {
			pr.Stop(fmt.Sprintf("Geo data is already the latest (%s).", job.Version))
		} else {
			pr.Stop(fmt.Sprintf("masir %s is already installed.", job.Version))
		}
	case pb.UpdateState_UPDATE_STATE_PAUSED:
		pr.Stop(fmt.Sprintf("Paused at %s. `masir update resume` continues it.", progressText(job)))
	case pb.UpdateState_UPDATE_STATE_STOPPED:
		pr.Stop("The update was stopped.")
	case pb.UpdateState_UPDATE_STATE_FAILED:
		if len(job.BlockedRules) > 0 { // the new version can't build some of the user's rules
			pr.Fail(fmt.Sprintf("Update failed: the new version can't build %s.", ofYourRules(len(job.BlockedRules))))
			adv, note := adviceForBrokenRules(job.BlockedRules)
			printFailureBody(problemText(job.BlockedRules), adv, note)
			return errReported
		}
		cliDiagnostic("Install update", errors.New(job.Error))
		headline, adv := friendlyUpdateError(job.Error)
		pr.Fail("Update failed: " + headline)
		printFailureBody("", adv, "")
		return errReported
	case pb.UpdateState_UPDATE_STATE_BLOCKED:
		pr.Stop("The new geo data isn't installed yet: it can't build some of your rules.")
		return blockedGeoUpdate(job)
	case pb.UpdateState_UPDATE_STATE_RESTARTING:
		pr.SetLabel("Starting masir " + job.Version)
		failed := false
		if err := awaitDaemon(job.Version); err != nil {
			cliDiagnostic("Restart after update", err)
			pr.Fail("Masir didn't reconnect after the update. Check masir status.")
			failed = true
		}
		if failed {
			return errReported
		}
		pr.Stop(fmt.Sprintf("The masir %s daemon is running.", job.Version))
		if err := updateSelf(job); err != nil {
			return err
		}
		if err := syncServiceBinary(job); err != nil {
			return err
		}
		warnIfRulesSuspended()
		return nil
	default:
		// The stream ended with the job still in a non-terminal state (checking,
		// downloading, verifying, installing or unspecified): the daemon went
		// away without finishing the update, which must not look like success.
		pr.Fail("Lost the daemon during the update.")
		return errReported
	}
	return nil
}

// awaitDaemon waits for the daemon to come back running version: launchd or systemd starts
// the service again, and a background daemon restarts itself.
var (
	awaitDaemonTimeout = 90 * time.Second // on a slow machine 30 of them until traffic is held
	awaitDaemonPoll    = 500 * time.Millisecond
	awaitStartedWait   = 10 * time.Second
	awaitRunningDaemon = runningDaemon
	awaitStartDaemon   = daemon
)

func awaitDaemon(version string) error {
	resetCachedClient()
	ctx, cancel := context.WithTimeout(appCtx, awaitDaemonTimeout)
	defer cancel()
	tick := time.NewTicker(awaitDaemonPoll)
	defer tick.Stop()
	want := strings.TrimPrefix(version, "v")
	check := func(c pb.DaemonServiceClient) error {
		gctx, gcancel := context.WithTimeout(appCtx, 2*time.Second)
		defer gcancel()
		res, err := c.GetStatus(gctx, &pb.GetStatusRequest{})
		if err != nil {
			return fmt.Errorf("the daemon didn't answer after the update: %v", message(err))
		}
		got := strings.TrimPrefix(res.GetStatus().GetVersion(), "v")
		if got != want {
			if got == "" {
				got = "unknown"
			}
			return fmt.Errorf("the daemon is running version %q, not the updated %s", got, want)
		}
		return nil
	}
	for {
		if c, ok := awaitRunningDaemon(); ok {
			gctx, gcancel := context.WithTimeout(appCtx, 2*time.Second)
			res, err := c.GetStatus(gctx, &pb.GetStatusRequest{})
			gcancel()
			if err == nil && strings.TrimPrefix(res.GetStatus().GetVersion(), "v") == want {
				return nil
			}
		}
		select {
		case <-appCtx.Done():
			return appCtx.Err()
		case <-ctx.Done():
			// Recheck an answering daemon rather than assuming the version changed:
			// accepting the old daemon here made `masir update` report success while
			// the old version still served.
			if c, ok := awaitRunningDaemon(); ok {
				return check(c)
			}
			// A daemon that answered earlier in the wait may have exited since.
			// Drop its cached client so the fallback start can't reuse a dead one.
			resetCachedClient()
			c, err := awaitStartDaemon() // a background daemon that didn't come back: start it
			if err != nil {
				return fmt.Errorf("the daemon didn't come back after the update: %v", message(err))
			}
			return awaitDaemonVersion(c, want)
		case <-tick.C:
		}
	}
}

// awaitDaemonVersion waits for a freshly started fallback daemon to report want.
func awaitDaemonVersion(c pb.DaemonServiceClient, want string) error {
	ctx, cancel := context.WithTimeout(appCtx, awaitStartedWait)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for {
		gctx, gcancel := context.WithTimeout(ctx, 2*time.Second)
		res, err := c.GetStatus(gctx, &pb.GetStatusRequest{})
		gcancel()
		if err == nil {
			got := strings.TrimPrefix(res.GetStatus().GetVersion(), "v")
			if got == want {
				return nil
			}
			if got == "" {
				got = "unknown"
			}
			return fmt.Errorf("the daemon is running version %q, not the updated %s", got, want)
		}
		lastErr = err
		select {
		case <-appCtx.Done():
			return appCtx.Err()
		case <-ctx.Done():
			if appCtx.Err() != nil {
				return appCtx.Err()
			}
			return fmt.Errorf("the updated daemon didn't answer: %v", message(lastErr))
		case <-tick.C:
		}
	}
}

// updateSelf puts the new binary in place of this one, when the daemon didn't already:
// it replaces the copy it runs from, which is a different file under the root service.
func updateSelf(job *pb.UpdateJob) error {
	if job.StagedDir == "" {
		return nil
	}
	name := "masir"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	src := filepath.Join(job.StagedDir, name)
	self, err := os.Executable()
	if err != nil {
		return nil
	}
	_, err = installSelf(src, self, job)
	return err
}

// installSelf is shared by downloaded updates and repairs from the service copy.
// Its boolean reports whether a printed recovery command still needs the source.
func installSelf(src, self string, job *pb.UpdateJob) (bool, error) {
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	if insideAppBundle(self) {
		// The CLI is the app's own copy. The app updater is the only writer of a
		// bundle: replacing a file inside it breaks its signature and turns a
		// user-writable directory into a root-owned update channel.
		trackSelfUpdate("app-bundle", false, job, nil)
		ui.Warn("This masir is part of the Masir app; update the app, which carries it.")
		return false, nil
	}
	if same, _ := sameContent(src, self); same {
		trackSelfUpdate("daemon", true, job, nil)
		ui.Success("masir " + job.Version + " is installed.")
		return false, nil
	}
	if err := replaceSelf(src, self); err != nil {
		if errors.Is(err, fs.ErrPermission) && !elevated() { // asking again wouldn't help root
			return finishSelfWithElevation(job, src, self)
		}
		cliDiagnostic("Replace masir", err)
		trackSelfUpdate("failed", false, job, err)
		ui.Warn(fmt.Sprintf("The daemon is updated to %s, but this copy of masir couldn't replace itself: %s", job.Version, friendlyFileError(err, self)))
		return false, nil
	}
	trackSelfUpdate("cli", true, job, nil)
	ui.Success("masir " + job.Version + " is installed.")
	return false, nil
}

func trackSelfUpdate(method string, success bool, job *pb.UpdateJob, err error) {
	props := map[string]any{"method": method, "success": success, "version": job.Version}
	if err != nil {
		for k, v := range errorProps(err) {
			props[k] = v
		}
	}
	captureEvent("self_update_finished", props)
}

// finishSelfWithElevation finishes the CLI update when the file needs root: the daemon
// may already be privileged and have done it; otherwise masir asks once, and if that is
// refused leaves a copyable command rather than a raw cp.
func finishSelfWithElevation(job *pb.UpdateJob, src, self string) (bool, error) {
	if !ui.Interactive() {
		selfUpdateHint(job, src, self)
		return true, nil
	}
	argv := updateSelfArgs(job, src, self)
	ui.Note(fmt.Sprintf("The daemon is updated to %s, but your copy of masir at %s is owned by %s.\n"+
		"masir can finish the update for you; %s.", job.Version, self, privilegeOwner, elevationAsk(thisMasir(argv)...)),
		ui.Yellow("▲ One more step"))
	err := elevate(argv...)
	switch {
	case err == nil:
		trackSelfUpdate("sudo", true, job, nil)
		ui.Success("masir " + job.Version + " is installed.")
		return false, nil
	case cancelled(err):
		return false, err
	case !errors.Is(err, errReported): // or sudo, or what was run, said why
		why, _ := describe(err)
		ui.Error(why)
	}
	selfUpdateHint(job, src, self)
	return true, nil
}

// updateSelfArgs are the arguments of that step. It brings the service up to date too if that
// needs root as well: doas may ask for the password every time.
func updateSelfArgs(job *pb.UpdateJob, src, self string) []string {
	argv := syncSelfArgs(src, self, selfUpdateSnapshot(src))
	if serviceNeedsRoot(job) {
		argv = append(argv, "--service-user", servedUser(""))
	}
	return argv
}

// serviceNeedsRoot reports whether syncServiceBinary would still ask for root after job.
func serviceNeedsRoot(job *pb.UpdateJob) bool {
	if elevated() || job.StagedDir == "" || !serviceIsInstalled() {
		return false
	}
	_, stale := staleServiceCopy(job)
	return stale || serviceUnitIsStale(servedUser(""))
}

// selfUpdateHint leaves one copyable command when masir can't finish by itself.
func selfUpdateHint(job *pb.UpdateJob, src, dst string) {
	trackSelfUpdate("manual", false, job, nil)
	ui.Warn("The daemon is updated, but this copy of masir still has the old version.")
	if runtime.GOOS == "windows" {
		ui.Message("Run this once as Administrator:")
	} else {
		ui.Message("To finish it yourself, run:")
	}
	ui.Command(syncSelfCommand(src, dst))
}

// syncSelfCommand is the manual fallback, safe to copy as one line.
func syncSelfCommand(src, dst string) string {
	cleanup := ""
	if selfUpdateSnapshot(src) {
		cleanup = " --cleanup-source"
	}
	if runtime.GOOS == "windows" {
		return fmt.Sprintf("%s daemon sync-self --from %s --to %s%s", quoteArg(dst), quoteArg(src), quoteArg(dst), cleanup)
	}
	return asRootCommand(fmt.Sprintf("%s daemon sync-self --from %s --to %s%s", quoteArg(dst), quoteArg(src), quoteArg(dst), cleanup))
}

func selfUpdateSnapshot(src string) bool {
	name := filepath.Base(src)
	stage := filepath.Base(filepath.Dir(src))
	return filepath.IsAbs(src) && (name == "masir" || name == "masir.exe") &&
		strings.HasPrefix(stage, ".cli-update-") && len(stage) > len(".cli-update-")
}

func syncSelfArgs(src, dst string, cleanup bool) []string {
	argv := []string{"daemon", "sync-self", "--from", src, "--to", dst}
	if cleanup {
		argv = append(argv, "--cleanup-source")
	}
	return argv
}

// quoteArg quotes a path for the shell the fallback command is copied into.
func quoteArg(s string) string {
	if runtime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// insideAppBundle reports whether path resolves into the desktop app's bundle: a macOS
// .app, or the resources/bin folder the app ships on Windows and Linux.
func insideAppBundle(path string) bool {
	if path == "" {
		return false
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	slash := filepath.ToSlash(path)
	// /opt/masir-desktop/bin is the .deb and .rpm layout: dpkg or rpm owns those files.
	if strings.Contains(slash, "/resources/bin/") || strings.Contains(slash, "/Resources/bin/") || strings.Contains(slash, "/opt/masir-desktop/bin/") {
		return true
	}
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		if strings.HasSuffix(p, ".app") {
			return true
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}

// friendlyFileError explains a failed file replacement without a raw Go error.
func friendlyFileError(err error, path string) string {
	msg := err.Error()
	switch {
	case os.IsPermission(err) || strings.Contains(msg, "permission denied"):
		return fmt.Sprintf("it doesn't have permission to write %s", path)
	case strings.Contains(msg, "read-only file system"):
		return fmt.Sprintf("%s is on a read-only filesystem", path)
	case strings.Contains(msg, "no space left on device"):
		return "the disk is full"
	case strings.Contains(msg, "text file busy"):
		return "the file is still running; try again in a moment"
	case strings.Contains(msg, "being used by another process"):
		return "another process is using the file; close it and try again"
	}
	return "the replacement failed. Check file permissions and retry"
}

// installPath pulls the path out of the daemon's "install <path>: <error>" message.
func installPath(raw string) string {
	rest, ok := strings.CutPrefix(raw, "install ")
	if !ok {
		return ""
	}
	if i := strings.Index(rest, ": "); i > 0 {
		return rest[:i]
	}
	return ""
}

// friendlyUpdateError turns the daemon's raw update failure into what went wrong and what
// to do next.
func friendlyUpdateError(raw string) (string, advice) {
	target := installPath(raw)
	if target == "" {
		target = "its files"
	}
	switch {
	case strings.Contains(raw, failure.DownloadStopped):
		return failure.DownloadStopped, advice{text: "What arrived is kept: the same command goes on from it."}
	case strings.Contains(raw, "permission denied"):
		return fmt.Sprintf("masir doesn't have permission to replace %s.", target),
			advice{"Install the root service, or move masir somewhere you can write:", []string{"masir daemon enable"}}
	case strings.Contains(raw, "read-only file system"):
		return fmt.Sprintf("%s is read-only.", target), advice{text: "Move masir to a directory you can write to."}
	case strings.Contains(raw, "no space left on device"):
		return "The disk is full.", advice{"Free some space, then try again:", []string{"masir update"}}
	case strings.Contains(raw, "text file busy"), strings.Contains(raw, "being used by another process"):
		return "The binary is in use.", advice{"Close the other masir process, then try again:", []string{"masir update"}}
	case strings.Contains(raw, "checksum"):
		return "Masir couldn't verify the download.", advice{"Download a fresh copy:", []string{"masir update"}}
	}
	return actionMessage(errors.New(raw), "couldn't install the update"), advice{"View diagnostics:", []string{"masir logs"}}
}

// syncServiceBinary brings the system service's own copy of masir up to the new
// version when the update didn't (it ran in a daemon that isn't the service, without
// the rights to write there), then its definition — a release that changes the unit
// must apply it, not leave it for the next reinstall.
func syncServiceBinary(job *pb.UpdateJob) error {
	if job.StagedDir == "" || !serviceIsInstalled() {
		return nil
	}
	err := syncServiceCopy(job)
	if rerr := reconcileServiceUnitFn(); rerr != nil {
		why := "."
		if !errors.Is(rerr, errReported) { // sudo, or what was run, said why
			why = ": " + message(rerr)
		}
		ui.Warn("The service definition wasn't updated" + why)
		ui.Info("Run `masir daemon enable` once to apply it.")
	}
	return err
}

// staleServiceCopy is the new masir that job staged, and whether the service's own copy is
// still another one.
func staleServiceCopy(job *pb.UpdateJob) (src string, stale bool) {
	dst := serviceBinaryPath()
	if _, err := os.Stat(dst); err != nil {
		return "", false
	}
	name := "masir"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	src = filepath.Join(job.StagedDir, name)
	same, _ := sameContent(src, dst)
	return src, !same || !service.BinaryReady(dst)
}

// syncServiceCopy is the binary half: the service's own copy of masir.
func syncServiceCopy(job *pb.UpdateJob) error {
	dst := serviceBinaryPath()
	src, stale := staleServiceCopy(job)
	if !stale {
		return nil
	}
	if !elevated() {
		argv := []string{"daemon", "sync-service", "--from", src, "--user", servedUser("")}
		ui.Note(fmt.Sprintf("masir's system service runs its own copy at %s, which only %s can change.\n"+
			"To update it to %s as well, so the service doesn't start the old version, "+elevationAsk(thisMasir(argv)...)+".",
			dst, privilegeOwner, job.Version), ui.Yellow("▲ Updating the system service"))
		if err := elevate(argv...); err != nil {
			if !errors.Is(err, errReported) {
				ui.Warn(fmt.Sprintf("The service still has the old version (%s). `masir daemon enable` updates it.", message(err)))
			}
			return nil
		}
		ui.Success("The system service is updated to " + job.Version + ".")
		return nil
	}
	if err := syncService(src, servedUser("")); err != nil {
		return err
	}
	ui.Success("The system service is updated to " + job.Version + ".")
	return nil
}

// daemonSyncService copies a new masir binary into the service's location. It's what
// syncServiceBinary runs with root rights.
func daemonSyncService(a args) error {
	user := a.str("user")
	if !elevated() {
		return elevate("daemon", "sync-service", "--from", a.str("from"), "--user", user)
	}
	return syncService(a.str("from"), user)
}

// daemonSyncSelf replaces a masir binary with a staged one. It's what updateSelf runs
// with root rights when the CLI's own copy is root-owned.
func daemonSyncSelf(a args) error {
	src, dst := a.str("from"), a.str("to")
	if src == "" {
		return fail("--from names the new masir binary")
	}
	if dst == "" {
		var err error
		if dst, err = self(); err != nil {
			return err
		}
	}
	if insideAppBundle(dst) {
		return fail("%s is part of the Masir app; update the app, which carries masir", dst)
	}
	cleanup := a.boolean("cleanup-source", false)
	var snapshotRoot *os.Root
	if cleanup {
		// Cleanup is opt-in and limited to our snapshot files. Pin the directory
		// and never recursively remove a path supplied to an elevated helper.
		if !selfUpdateSnapshot(src) {
			return fail("--cleanup-source only accepts a private CLI update snapshot")
		}
		stageInfo, err := os.Lstat(filepath.Dir(src))
		if err != nil || !stageInfo.IsDir() || stageInfo.Mode()&os.ModeSymlink != 0 {
			return fail("the CLI update snapshot directory is missing or is a link")
		}
		snapshotRoot, err = os.OpenRoot(filepath.Dir(src))
		if err != nil {
			return err
		}
		defer snapshotRoot.Close()
		sourceInfo, err := snapshotRoot.Lstat(filepath.Base(src))
		if err != nil || !sourceInfo.Mode().IsRegular() {
			return fail("the CLI update snapshot must be a regular file")
		}
		if targetInfo, err := os.Stat(dst); err == nil && os.SameFile(sourceInfo, targetInfo) {
			return fail("the CLI update snapshot must differ from the destination")
		}
	}
	if !elevated() {
		return elevate(syncSelfArgs(src, dst, cleanup)...)
	}
	if err := replaceSelf(src, dst); err != nil {
		cliDiagnostic("Replace masir", err)
		return fail("replace %s: %s", dst, friendlyFileError(err, dst))
	}
	if user := a.str("service-user"); user != "" {
		if err := syncService(src, user); err != nil { // the masir that asked looks again, and says what is left
			cliDiagnostic("Update the service's masir", err)
			ui.Warn("The system service wasn't updated with it: " + message(err))
		}
	}
	if snapshotRoot != nil {
		if err := snapshotRoot.Remove(filepath.Base(src)); err != nil {
			cliDiagnostic("Remove update snapshot", err)
			ui.Warn("Masir was installed, but the temporary update files couldn't be removed.")
			return nil
		}
		snapshotRoot.Close()
		_ = os.Remove(filepath.Dir(src)) // remove only an empty directory
	}
	return nil
}

func syncService(src, user string) error {
	if src == "" {
		return fail("--from names the new masir binary")
	}
	if _, err := os.Stat(src); err != nil {
		return err
	}
	dst := serviceBinaryPath()
	if runtime.GOOS == "linux" {
		if same, _ := sameContent(src, dst); same {
			if err := service.EnsureBinaryReady(dst); err != nil {
				return err
			}
			if user == "" {
				return nil
			}
			return syncServiceUnit(user)
		}
	}
	stopped, err := stopServiceForInstallFn()
	if err != nil { // Windows can't replace a running executable
		return fmt.Errorf("couldn't stop the masir service before replacing its binary: %w", err)
	}
	fail := func(err error) error {
		return restartServiceAfterFailure(stopped, err)
	}
	ok, err := copyFileVerified(src, dst, 0o755)
	if err != nil {
		return fail(err)
	}
	if !ok {
		return fail(fmt.Errorf("the service's copy of masir doesn't match the verified download"))
	}
	applyFileIcon(dst, filepath.Dir(dst))
	if err := labelServiceBinary(dst); err != nil {
		return fail(err)
	}
	if user == "" {
		return nil
	}
	if err := syncServiceUnit(user); err != nil {
		return fail(err)
	}
	return nil
}

var renameFile = os.Rename

func replaceSelf(src, dst string) error {
	return replaceSelfFor(runtime.GOOS, src, dst, renameFile)
}

func replaceSelfFor(goos, src, dst string, rename func(string, string) error) error {
	tmp := dst + ".new"
	if err := copyFile(src, tmp, 0o755); err != nil {
		return err
	}
	if goos == "windows" { // a running .exe can be renamed but not overwritten
		os.Remove(dst + ".old")
		if err := rename(dst, dst+".old"); err != nil {
			os.Remove(tmp)
			return err
		}
		if err := rename(tmp, dst); err != nil {
			os.Remove(tmp)
			if rerr := rename(dst+".old", dst); rerr != nil {
				return fmt.Errorf("%w (and couldn't restore %s: %v)", err, dst, rerr)
			}
			return err
		}
		return nil
	}
	if err := rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func sameContent(a, b string) (bool, error) {
	sa, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	sb, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	if os.SameFile(sa, sb) {
		return true, nil
	}
	if sa.Size() != sb.Size() {
		return false, nil
	}
	ha, err := hashFile(a)
	if err != nil {
		return false, err
	}
	hb, err := hashFile(b)
	return err == nil && ha == hb, err
}

func hashFile(path string) ([32]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return [32]byte{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return [32]byte{}, err
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out, nil
}

func updateWord(t pb.UpdateTarget) string {
	if t == pb.UpdateTarget_UPDATE_TARGET_GEO {
		return "geo data"
	}
	return "masir"
}

func stateText(j *pb.UpdateJob) string {
	switch j.State {
	case pb.UpdateState_UPDATE_STATE_CHECKING:
		return "Finding the latest release"
	case pb.UpdateState_UPDATE_STATE_VERIFYING:
		return "Verifying checksums"
	case pb.UpdateState_UPDATE_STATE_INSTALLING:
		return "Installing " + j.Version
	case pb.UpdateState_UPDATE_STATE_PAUSED:
		return "Paused at " + progressText(j)
	}
	return capitalize(strings.ToLower(strings.TrimPrefix(j.State.String(), "UPDATE_STATE_")))
}

func progressText(j *pb.UpdateJob) string {
	if j.BytesTotal <= 0 {
		return ui.Bytes(j.BytesDone)
	}
	return fmt.Sprintf("%d%% · %s of %s", j.BytesDone*100/j.BytesTotal, ui.Bytes(j.BytesDone), ui.Bytes(j.BytesTotal))
}

func jobSummary(j *pb.UpdateJob) string {
	when := ""
	if j.FinishedAtMs > 0 {
		when = ui.Dim(" (" + time.UnixMilli(j.FinishedAtMs).Format("15:04") + ")")
	}
	switch j.State {
	case pb.UpdateState_UPDATE_STATE_UNSPECIFIED:
		return "no update since the daemon started"
	case pb.UpdateState_UPDATE_STATE_PAUSED:
		return "paused at " + progressText(j) + " — `masir update resume` continues it"
	case pb.UpdateState_UPDATE_STATE_DONE:
		return "updated to " + j.Version + when
	case pb.UpdateState_UPDATE_STATE_UP_TO_DATE:
		return "already the latest (" + j.Version + ")" + when
	case pb.UpdateState_UPDATE_STATE_FAILED:
		headline, _ := friendlyUpdateError(j.Error)
		return ui.Red("failed: "+headline) + when
	case pb.UpdateState_UPDATE_STATE_BLOCKED:
		return ui.Yellow(fmt.Sprintf("not installed: the new data can't build %s", ofYourRules(len(j.BlockedRules)))) + when
	case pb.UpdateState_UPDATE_STATE_STOPPED:
		return "stopped" + when
	}
	return stateText(j)
}

// isDevVersion reports whether v isn't a release version (release builds are stamped
// without the tag's "v", so "0.2.1" and "v0.2.1" are both releases; a plain build is "dev").
func isDevVersion(v string) bool {
	v = strings.TrimPrefix(v, "v")
	return v == "" || v[0] < '0' || v[0] > '9'
}
