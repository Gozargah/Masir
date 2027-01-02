package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// The GUI asks the daemon for a release when the person opens the panel or focuses the
// window, at most every updateForegroundEvery: a daily cache would leave a security
// release unnoticed for a day. It asks the signed app feed when that release is one the
// feed hasn't answered for, and every updateFeedEvery regardless, since the app is
// released from the same tag but may one day not be.
const (
	// updateCheckEvery is how old the daemon's release check may be before a status
	// makes the GUI ask for a newer one.
	updateCheckEvery = 24 * time.Hour
	// updateForegroundEvery is what opening the panel, or focusing the window, asks for.
	updateForegroundEvery = 10 * time.Minute
	// updateFeedEvery is the fallback cadence for the signed desktop app feed.
	updateFeedEvery = 6 * time.Hour
	// updateRetryWait is how soon a failed check is tried again. A lost network at launch
	// must not hide a security update for a day, and a failing GitHub must not be asked
	// on every open.
	updateRetryWait = 15 * time.Minute
)

// updatePhase is what the footer's update control shows.
type updatePhase int

const (
	updateIdle updatePhase = iota
	updateAvailable
	updateStarting
	updateDownloading
	updatePaused
	updateVerifying
	updateInstalling
	updateRestarting
	updateAppDownloading
	updateAppPaused
	updateAppInstalling
	updateReady
	updateAuthorizing
	updateFailed
)

// updateState is the daemon's release check, the desktop app's signed update, and the
// job in progress. It is read and written on the main thread only.
type updateState struct {
	phase    updatePhase
	rel      *pb.ReleaseInfo
	app      *mygo.Update
	job      *pb.UpdateJob
	err      string
	checking bool
	// appCheckedVersion is the release the signed app feed last answered for,
	// appCheckedAt is when it answered, and appAttempt is when it was last asked, so a
	// failed check is retried later rather than on every status.
	appCheckedVersion string
	appCheckedAt      time.Time
	appAttempt        time.Time
	appChecking       bool
	// lastAttempt keeps a failed release check from being repeated on every status, and
	// lastForeground is the last check an open panel asked for.
	lastAttempt    time.Time
	lastForeground time.Time
	manualQueued   bool // a tray click during an automatic check
	manualActive   bool
	upToDate       bool // the footer says so for a moment after a manual check
	installGen     uint64
	lastStart      int64
	// parts counts separate payloads. Only a two-payload update shows part numbers.
	parts int
	// download progress for the app update; the daemon job has its own bytes.
	progress, total int64
	appPaused       bool
	appCancel       context.CancelFunc
	appRun          int
	appSync         bool
	appInstallDone  chan struct{}
	installReady    func()
	watchCancel     context.CancelFunc
	watchGen        uint64
	ignoreBusy      bool
	attached        bool
	attaching       bool
	sawJob          bool // the current watch stream saw a job that was doing something
	restarting      bool
	// tunWasOn remembers the tunnel before a daemon update, so the update can report
	// that it didn't come back instead of calling itself installed.
	tunWasOn bool
	// gapSeen is the daemon/app version pair already checked, so a persistent gap asks
	// for a fresh release once instead of on every status.
	gapSeen string
	// Local discovery offers an explicit action; only a click enters bundleSync.
	// bundleGap remembers a dismissed version pair without contacting the service.
	bundleOffer bool
	unitPending bool
	bundleSync  bool
	bundleGap   string
	// block says why MyGo can't replace this app; a .deb or .rpm is updated by its
	// package manager instead. pkgSync says that flow owns the control, and pkgDir is
	// the download it keeps for a retry.
	block      installBlock
	pkgSync    bool
	pkgDir     string
	pkgVersion string // the release the package flow downloads
	// pkgLast is closed when the last download or cleanup of the package cache ends.
	pkgLast chan struct{}
	// wantApp says the person asked for the update and the app feed hasn't answered yet.
	// A bundled daemon is updated by the app, so the answer decides what runs.
	wantApp bool
	// wantUpdate waits for the desktop feed before choosing the complete update path.
	wantUpdate bool
	// relaunchAfterRestart relaunches the app once a bundled daemon has restarted into
	// the app update's copy.
	relaunchAfterRestart bool
	// relaunching says the quit now starting is an update's relaunch, not the person
	// leaving: the app comes back, so masir stays on (see disconnectOnQuit).
	relaunching bool
	// revealedVersion is the dismissed release the person asked to see again by
	// checking manually; an explicit dismiss clears it.
	revealedVersion string
	// dismissGen increments on every explicit dismissal, so a manual check that
	// was already running can't reveal a release the person dismissed meanwhile.
	dismissGen uint64
	// channelSynced/channel keep MyGo's prereleases feed and cached check state aligned
	// with the saved update channel; generations discard stale in-flight check answers.
	channelSynced  bool
	channel        pb.UpdateChannel
	channelDirty   bool
	daemonCheckGen uint64
	appCheckGen    uint64
}

// daemonWaitTimeout bounds how long a restarted daemon may take to answer with the new
// version (and the tunnel). Tests shorten it.
var daemonWaitTimeout = 2 * time.Minute

// updateCheckWait is how long the app waits for a check, the daemon's and the app feed's:
// the daemon ends its own a little earlier and says why. Tests shorten it.
var updateCheckWait = limits.Action + limits.Grace

func updateCheckContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), updateCheckWait)
}

// updateCheckError names a check that reached its limit, whoever ended it.
func updateCheckError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded {
		return fmt.Errorf("%s: %v", failure.CheckTimedOut, err)
	}
	return err
}

func updateCheckTimedOut(err error) bool {
	return err != nil && strings.Contains(err.Error(), failure.CheckTimedOut)
}

// askDaemonRelease asks the daemon for a release, within ctx whatever it takes to reach it.
func (a *app) askDaemonRelease(ctx context.Context, req *pb.CheckUpdateRequest) (*pb.CheckUpdateResponse, error) {
	res, err := callRPCContext(ctx, func(ctx context.Context) (*pb.CheckUpdateResponse, error) {
		return a.d.CheckUpdate(ctx, req)
	})
	return res, updateCheckError(err)
}

// The app's updater is behind variables so tests do not need a signed release or a
// running application.
var (
	preparedUpdatesEnabled   = preparedUpdateSupported
	confirmPreparedUpdates   = preparedUpdateSupported
	installPreparedAppUpdate = installPreparedUpdate
	importSharedComponents   = importDesktopComponents
	appUpdatesEnabled        = func() bool { return mygo.Updater.Enabled() }
	setAppPrereleases        = func(on bool) { mygo.Updater.SetPrereleases(on) }
	checkAppUpdate           = func(ctx context.Context) (*mygo.Update, error) { return mygo.Updater.Check(ctx) }
	installAppUpdate         = func(ctx context.Context, u *mygo.Update, progress func(int64, int64)) error {
		return u.Install(ctx, progress)
	}
	relaunchApp             = func() { mygo.App.Relaunch() }
	reconcileUpdatedService = func() error {
		if service.Installed() {
			return applyServiceUnit()
		}
		return nil
	}
)

// observeUpdates takes the daemon's latest release and starts a check when the cached
// one is missing or older than the check interval.
func (a *app) observeUpdates(st *pb.Status) {
	if !a.pend.updateChannel.inFlight() {
		if pendingCh, ok := a.pend.updateChannel.get(); ok {
			a.onUpdateChannelChanged(pendingCh, false)
		} else {
			rawCh := st.GetSettings().GetUpdateChannel()
			a.rememberUpdateChannel(rawCh)
			a.onUpdateChannelChanged(a.rememberedChannel, false)
		}
	}
	// A new daemon: its ignored version is gone, and its release cache with it.
	// While an update is busy its restart verification still owns the cached state,
	// so leave the restart token unconsumed until that work has settled instead of
	// recording lastStart while skipping the invalidation.
	start := st.GetStartedAtMs()
	if start != 0 {
		switch {
		case a.updates.state.lastStart == 0:
			a.updates.state.lastStart = start
		case start != a.updates.state.lastStart && !a.busyUpdate():
			a.resetDaemonReleaseCache()
			a.updates.state.lastStart = start
		}
	}
	if rel := st.GetLatestRelease(); rel != nil {
		a.applyRelease(rel)
	}
	// A status without a release (a daemon that restarted, or one that hasn't checked
	// yet) is not news that the release is gone: it keeps the answer the last check
	// brought, and a daemon restart clears it above.
	if a.offerBundledDaemonUpdate(st) {
		return
	}
	a.noteVersionGap(st)
	a.maybeCheckUpdates()
	a.ensureUpdateWatch(false)
}

// resetDaemonReleaseCache forgets everything the previous daemon process's release
// answer left behind. The phase is only returned to idle when it is an offer, never
// while an update is in progress.
func (a *app) resetDaemonReleaseCache() {
	st := &a.updates.state
	st.rel = nil
	st.revealedVersion = ""
	st.app = nil
	st.appCheckedVersion = ""
	st.appCheckedAt = time.Time{}
	st.lastAttempt = time.Time{}
	st.attached = false
	a.setUpdateWatchUnsupported(false)
	updateWatchRevision.Delete(a)
	if !st.bundleSync && (st.phase == updateAvailable || st.phase == updateFailed) {
		st.phase = updateIdle
	}
}

// updateWatchUnsupported remembers that this daemon doesn't implement WatchUpdate, so
// status revisions don't retry the RPC in a loop. Opening the panel or a daemon restart
// clears it and tries once more. updateWatchRevision remembers the status revision last
// attached for, so an identical status doesn't reopen an idle stream.
var (
	updateWatchUnsupported sync.Map // map[*app]bool
	updateWatchRevision    sync.Map // map[*app]uint64
)

func (a *app) setUpdateWatchUnsupported(v bool) {
	if v {
		updateWatchUnsupported.Store(a, true)
		return
	}
	updateWatchUnsupported.Delete(a)
}

func (a *app) updateWatchIsUnsupported() bool {
	_, ok := updateWatchUnsupported.Load(a)
	return ok
}

// ensureUpdateWatch attaches to the daemon's update job stream when none is attached.
// Idle streams (and attach errors) clear attached so the next status revision or panel
// open can try again; an unsupported RPC waits for an explicit foreground open or daemon
// restart. An identical status does not reopen an idle stream.
func (a *app) ensureUpdateWatch(force bool) {
	st := &a.updates.state
	if force {
		a.setUpdateWatchUnsupported(false)
	}
	if st.attached || st.bundleSync || st.pkgSync || st.appSync || a.updateWatchIsUnsupported() {
		return
	}
	rev := a.status.GetRevision()
	if !force {
		if last, ok := updateWatchRevision.Load(a); ok && last.(uint64) == rev {
			return
		}
	}
	updateWatchRevision.Store(a, rev)
	st.attached = true
	a.watchDaemonUpdateFor(true)
}

// onUpdateChannelChanged keeps the app updater's prereleases flag synced with ch and
// drops cached update state from the previous channel. Must be called on the UI thread.
func (a *app) onUpdateChannelChanged(ch pb.UpdateChannel, forceCheck bool) {
	ch = normalizeUpdateChannel(ch)
	st := &a.updates.state
	prev := normalizeUpdateChannel(st.channel)
	if !st.channelSynced {
		st.channelSynced = true
		st.channel = ch
		setAppPrereleases(ch == pb.UpdateChannel_UPDATE_CHANNEL_BETA)
		if prev == ch && !forceCheck {
			return
		}
	} else if st.channel == ch && !forceCheck {
		a.flushDeferredChannelInvalidation(false)
		return
	}
	st.channel = ch
	st.revealedVersion = ""
	setAppPrereleases(ch == pb.UpdateChannel_UPDATE_CHANNEL_BETA)
	st.daemonCheckGen++
	st.appCheckGen++
	st.checking = false
	st.appChecking = false
	// The answer a manual check waits for is about the old channel: ask again.
	st.manualQueued, st.manualActive = st.manualQueued || st.manualActive, false
	if st.phase == updateStarting && (st.wantUpdate || st.wantApp) && !st.restarting {
		st.wantUpdate = false
		st.wantApp = false
		st.phase = updateIdle
		st.err = ""
	}
	if a.busyUpdate() || st.restarting {
		st.channelDirty = true
		st.manualQueued = false // the update in progress owns the control
		return
	}
	// A waiting manual check asks the daemon by force itself: one request is enough.
	a.resetChannelCache(forceCheck && !st.manualQueued)
	a.runQueuedManualCheck()
}

func (a *app) resetChannelCache(forceCheck bool) {
	st := &a.updates.state
	st.channelDirty = false
	st.rel = nil
	st.revealedVersion = ""
	st.app = nil
	st.appCheckedVersion = ""
	st.appCheckedAt = time.Time{}
	st.appAttempt = time.Time{}
	st.lastAttempt = time.Time{}
	st.gapSeen = ""
	if !st.bundleSync && !st.bundleOffer && (st.phase == updateAvailable || st.phase == updateFailed) {
		st.phase = updateIdle
		st.err = ""
	}
	if forceCheck {
		a.checkDaemonReleaseForce()
	}
}

func (a *app) flushDeferredChannelInvalidation(forceCheck bool) bool {
	st := &a.updates.state
	if !st.channelDirty || a.busyUpdate() || st.restarting {
		return false
	}
	a.resetChannelCache(forceCheck)
	return true
}

// applyRelease takes a release check and updates what the control offers.
func (a *app) applyRelease(rel *pb.ReleaseInfo) {
	if rel != nil && rel.GetChannel() != pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED &&
		a.updates.state.channelSynced &&
		normalizeUpdateChannel(rel.GetChannel()) != a.updates.state.channel {
		return
	}
	a.updates.state.rel = rel
	if a.updates.state.phase == updateAvailable && !a.hasUpdate() {
		a.updates.state.phase = updateIdle
	}
	if a.updates.state.phase == updateIdle && a.hasUpdate() {
		a.updates.state.phase = updateAvailable
	}
}

// noteVersionGap notices that the app and the daemon run different releases. The
// daemon's release check is cached for a day, so it can still say "up to date" for the
// old version; ask GitHub through it with Force. When the app is already past the
// daemon (an app-only update), finish the same transaction by updating the service
// only after an explicit click. A gap that is still there is not checked again.
func (a *app) noteVersionGap(st *pb.Status) {
	if a.busyUpdate() || a.updates.state.checking || a.updates.state.restarting {
		return
	}
	if a.version == "" || st.GetVersion() == "" {
		return
	}
	if sameVersion(a.version, st.GetVersion()) {
		a.updates.state.gapSeen = ""
		return
	}
	gap := a.version + "|" + st.GetVersion()
	if a.updates.state.gapSeen == gap {
		return
	}
	a.updates.state.gapSeen = gap
	a.updates.state.checking = true
	gen := a.updates.state.daemonCheckGen
	a.async(func() {
		ctx, cancel := updateCheckContext()
		res, err := a.askDaemonRelease(ctx, &pb.CheckUpdateRequest{Force: true})
		cancel()
		a.postUI(func() {
			if a.updates.state.daemonCheckGen != gen {
				return
			}
			a.updates.state.checking = false
			defer a.runQueuedManualCheck()
			if a.offerBundledDaemonUpdate(a.status) {
				return
			}
			if err != nil {
				recordFailure("Automatic daemon update check", err.Error())
				a.answerQueuedManualCheck(err)
			}
			if err == nil && res.GetRelease() != nil {
				a.applyRelease(res.GetRelease())
			}
			a.maybeCheckUpdates()
		})
	})
}

// maybeCheckUpdates is the status-driven check: the daemon's daily cache is what it
// trusts, so a status only asks when that cache is a day old.
func (a *app) maybeCheckUpdates() {
	a.refreshUpdateCheck(updateCheckEvery)
}

// checkForUpdateOnForeground is what opening the panel, or focusing the window, asks for:
// a release reflected while the person is looking, at most every updateForegroundEvery.
// It is cheap when nothing changed: the daemon answers a conditional check with a 304
// that carries no body.
func (a *app) checkForUpdateOnForeground() {
	// Opening the panel or focusing the window is a chance to pick up a CLI/external
	// update job whose start never passed through the GUI, and to retry a watch stream
	// that previously reported itself unsupported.
	a.ensureUpdateWatch(true)
	if !a.updates.state.lastForeground.IsZero() && time.Since(a.updates.state.lastForeground) < updateForegroundEvery {
		return
	}
	a.updates.state.lastForeground = time.Now()
	a.refreshUpdateCheck(updateForegroundEvery)
}

// refreshUpdateCheck asks the daemon for a release younger than maxAge, then the signed
// app feed for a release it hasn't answered for. Neither call polls.
func (a *app) refreshUpdateCheck(maxAge time.Duration) {
	if a.updates.state.manualQueued || a.updates.state.manualActive {
		return
	}
	if a.busyUpdate() || a.updates.state.checking || a.updates.state.restarting {
		return
	}
	a.flushDeferredChannelInvalidation(false)
	rel := a.updates.state.rel
	if rel == nil || time.Since(time.UnixMilli(rel.GetCheckedAtMs())) >= maxAge {
		if a.updates.state.lastAttempt.IsZero() || time.Since(a.updates.state.lastAttempt) >= updateRetryWait {
			a.updates.state.lastAttempt = time.Now()
			a.checkDaemonRelease(maxAge)
			return // its answer asks the app feed, with the release it brought
		}
		// A recent attempt failed, or a daemon too old to accept max age keeps answering
		// from its own cache. The feed is still worth asking: it is the app's own.
	}
	a.checkAppFeed()
}

// appFeedDue reports whether the signed app feed should be asked: a release version it
// hasn't answered for, updateFeedEvery since it last answered, or a check that never
// succeeded. With no daemon release at all the feed is still asked on its own schedule,
// because the app carries a daemon and can fix one that won't start.
func (a *app) appFeedDue() bool {
	rel := a.updates.state.rel
	if rel != nil && a.ignored(rel.GetLatestVersion()) {
		return false
	}
	if !a.appFeedAnswered() {
		return true
	}
	return time.Since(a.updates.state.appCheckedAt) >= updateFeedEvery
}

// appFeedAnswered reports whether the signed app feed has answered for the release the
// daemon last reported.
func (a *app) appFeedAnswered() bool {
	rel := a.updates.state.rel
	return rel != nil && !a.updates.state.appCheckedAt.IsZero() && a.updates.state.appCheckedVersion == rel.GetLatestVersion()
}

// checkAppFeed asks the app feed when it is due, and not again until a failed check may
// be retried.
func (a *app) checkAppFeed() {
	if !a.appFeedDue() {
		return
	}
	if !a.updates.state.appAttempt.IsZero() && time.Since(a.updates.state.appAttempt) < updateRetryWait {
		return
	}
	a.checkAppRelease()
}

// checkDaemonRelease asks the daemon for the latest release, saying how old an answer it
// may give. A daemon that predates the hint ignores it and answers from its own cache.
func (a *app) checkDaemonRelease(maxAge time.Duration) {
	a.requestDaemonRelease(maxAge, false)
}

func (a *app) checkDaemonReleaseForce() {
	a.requestDaemonRelease(0, true)
}

func (a *app) requestDaemonRelease(maxAge time.Duration, force bool) {
	a.updates.state.checking = true
	a.updates.state.lastAttempt = time.Now()
	gen := a.updates.state.daemonCheckGen
	req := &pb.CheckUpdateRequest{Force: force}
	if !force {
		req.MaxAgeMs = maxAge.Milliseconds()
	}
	a.async(func() {
		ctx, cancel := updateCheckContext()
		res, err := a.askDaemonRelease(ctx, req)
		cancel()
		a.postUI(func() {
			if a.updates.state.daemonCheckGen != gen {
				return
			}
			a.updates.state.checking = false
			defer a.runQueuedManualCheck()
			if a.offerBundledDaemonUpdate(a.status) {
				return
			}
			if err != nil {
				recordFailure("Automatic daemon update check", err.Error())
				a.answerQueuedManualCheck(err)
			}
			if err == nil && res.GetRelease() != nil {
				// The attempt worked, so a later open may ask again: the retry wait is
				// for failures, and an open should not inherit the launch check's.
				a.updates.state.lastAttempt = time.Time{}
				a.applyRelease(res.GetRelease())
			}
			a.maybeCheckUpdates()
		})
	})
}

// checkAppRelease asks MyGo for a signed update of the desktop app itself.
func (a *app) checkAppRelease() {
	if a.updates.state.appChecking {
		return
	}
	key := ""
	if a.updates.state.rel != nil {
		key = a.updates.state.rel.GetLatestVersion()
	}
	a.updates.state.appAttempt = time.Now()
	if !appUpdatesEnabled() {
		a.updates.state.appCheckedVersion, a.updates.state.appCheckedAt = key, time.Now()
		if a.updates.state.wantApp {
			a.updates.state.wantApp = false
			a.updates.state.phase = updateIdle
		}
		return
	}
	a.updates.state.appChecking = true
	gen := a.updates.state.appCheckGen
	a.async(func() {
		ctx, cancel := updateCheckContext()
		u, err := checkAppUpdate(ctx)
		cancel()
		err = updateCheckError(err)
		a.postUI(func() {
			if a.updates.state.appCheckGen != gen {
				return
			}
			defer a.runQueuedManualCheck()
			if err != nil && !a.updates.state.wantUpdate {
				recordFailure("Automatic desktop update check", err.Error())
				a.answerQueuedManualCheck(err)
			}
			a.completeAppCheck(key, u, err)
		})
	})
}

// Both the tray and automatic checks may have an Update click waiting on
// the same feed. Always resolve that click, including failed feed requests.
func (a *app) completeAppCheck(key string, u *mygo.Update, err error) {
	a.updates.state.appChecking = false
	if err == nil {
		a.updates.state.app = u
		// Keyed by the release the answer belongs to, so a release that appeared
		// while this was in flight asks the feed again rather than trusting it.
		a.updates.state.appCheckedVersion, a.updates.state.appCheckedAt = key, time.Now()
	}
	if a.updates.state.wantUpdate {
		a.updates.state.wantUpdate = false
		// A CLI update that arrived during the feed request owns the UI.
		if a.updates.state.job != nil && updateActive(a.updates.state.job.GetState()) {
			return
		}
		if err != nil {
			a.updates.state.phase = updateFailed
			a.updates.state.err = reportError("Check app release", err, "try checking for updates again later")
			return
		}
		// A newer release arrived while the feed was in flight. Resolve
		// that release before selecting its installer as well.
		if key != a.updates.state.rel.GetLatestVersion() {
			a.updates.state.wantUpdate = true
			a.checkAppRelease()
			return
		}
		a.updates.state.phase = updateAvailable
		a.startUpdate()
		return
	}
	if a.updates.state.wantApp {
		a.updates.state.wantApp = false
		if u != nil {
			a.startAppUpdate()
			return
		}
		a.updates.state.phase = updateIdle
		a.updates.state.err = ""
	}
	if a.updates.state.phase == updateAvailable && !a.hasUpdate() {
		a.updates.state.phase = updateIdle
	}
	if a.updates.state.phase == updateIdle && a.hasUpdate() {
		a.updates.state.phase = updateAvailable
	}
}

// ignored reports whether this version is hidden by the daemon's ignore, unless a
// manual check asked to see it again.
func (a *app) ignored(version string) bool {
	if a.updates.state.revealedVersion != "" && sameVersion(a.updates.state.revealedVersion, version) {
		return false
	}
	hidden := a.updates.state.rel.GetIgnoredVersion()
	return hidden != "" && sameVersion(hidden, version)
}

func sameVersion(a, b string) bool {
	return strings.TrimPrefix(strings.TrimSpace(a), "v") == strings.TrimPrefix(strings.TrimSpace(b), "v")
}

// A foreground check may have started just before the tray click. Let it
// finish, then force one fresh check for all the waiting clicks.
func (a *app) runQueuedManualCheck() {
	st := &a.updates.state
	if st.manualQueued && !st.checking && !st.appChecking {
		st.manualQueued = false
		a.checkForUpdatesManual()
	}
}

// answerQueuedManualCheck gives a click that waited for an automatic check its failure, when
// that check reached the limit: a second one would have the person wait as long again.
func (a *app) answerQueuedManualCheck(err error) {
	if a.updates.state.manualQueued && updateCheckTimedOut(err) {
		a.updates.state.manualQueued = false
		a.fail("Couldn't check for updates", err)
	}
}

// notifyAwayFromFooter says something about updates that the main page's footer shows by
// itself: a notice is for the other pages.
func (a *app) notifyAwayFromFooter(message string) {
	if a.path != mainPath {
		a.notify(message)
	}
}

func (a *app) checkForUpdatesManual() {
	a.checkForUpdatesManualAttempt(true)
}

func (a *app) checkForUpdatesManualAttempt(allowRetry bool) {
	st := &a.updates.state
	if a.busyUpdate() || st.restarting {
		a.notifyAwayFromFooter("An update is already in progress")
		return
	}
	st.upToDate = false
	if a.pend.updateChannel.inFlight() {
		// Runs once the channel is saved, or isn't. A check already running answers this
		// click too: nothing would run one queued behind it.
		st.manualQueued = !st.manualActive
		a.notifyAwayFromFooter("Checking for updates…")
		return
	}
	if st.checking || st.appChecking {
		st.manualQueued = !st.manualActive
		a.notifyAwayFromFooter("Checking for updates…")
		return
	}
	a.flushDeferredChannelInvalidation(false)
	checkDaemon, checkApp := a.reachable, appUpdatesEnabled()
	if !checkDaemon && !checkApp {
		a.notifyWarning("Waiting for the masir daemon to start")
		return
	}
	st.manualActive = true
	st.checking, st.appChecking = checkDaemon, checkApp
	if checkDaemon {
		st.lastAttempt = time.Now()
	}
	if checkApp {
		st.appAttempt = time.Now()
	}
	dGen, aGen, iGen := st.daemonCheckGen, st.appCheckGen, st.installGen
	dismissGen := st.dismissGen
	previous := st.rel.GetLatestVersion()
	a.async(func() {
		var rel *pb.ReleaseInfo
		var appUpd *mygo.Update
		var dErr, appErr error
		key := previous
		ctx, cancel := updateCheckContext() // for both: the person waits for one check
		defer cancel()
		if checkDaemon {
			res, err := a.askDaemonRelease(ctx, &pb.CheckUpdateRequest{Force: true})
			dErr = err
			if err == nil {
				rel = res.GetRelease()
				if rel == nil {
					dErr = errors.New("no release information from the daemon")
				} else {
					key = rel.GetLatestVersion()
				}
			}
		}
		if checkApp {
			appUpd, appErr = checkAppUpdate(ctx)
			appErr = updateCheckError(appErr)
		}
		a.postUI(func() {
			if st.daemonCheckGen != dGen || st.appCheckGen != aGen {
				return
			}
			st.manualActive, st.checking = false, false
			if st.installGen != iGen {
				// Only the feed answer requested by the installer is still relevant.
				if checkApp && (st.wantUpdate || st.wantApp) {
					a.completeAppCheck(key, appUpd, appErr)
				} else if checkApp {
					st.appChecking = false
				}
				return
			}
			staleDaemon := false
			if rel != nil {
				st.lastAttempt = time.Time{}
				if st.rel.GetLatestVersion() == previous {
					if st.dismissGen != dismissGen {
						// An explicit dismissal completed while the app feed was
						// still pending; keep it on this older daemon response.
						if hidden := st.rel.GetIgnoredVersion(); hidden != "" {
							rel = proto.Clone(rel).(*pb.ReleaseInfo)
							rel.IgnoredVersion = hidden
						}
					}
					a.applyRelease(rel)
				} else {
					staleDaemon = true
				}
			}
			if checkApp {
				installWaiting := st.wantUpdate || st.wantApp
				a.completeAppCheck(key, appUpd, appErr)
				if installWaiting {
					return // installation progress or a retryable error owns the UI
				}
			}
			if st.dismissGen == dismissGen {
				// An explicit check brings a dismissed release back, for the daemon,
				// the desktop app and a packaged install alike. The next explicit
				// dismiss hides it again.
				if rel != nil && !staleDaemon {
					if r := st.rel; r.GetAvailable() && a.ignored(r.GetLatestVersion()) {
						st.revealedVersion = r.GetLatestVersion()
					}
					if v := packageTargetVersion(st.rel); st.block != blockNone && newerRelease(v, a.version) && a.ignored(v) {
						st.revealedVersion = v
					}
				}
				if appErr == nil && appUpd != nil && a.ignored(appUpd.Version) {
					st.revealedVersion = appUpd.Version
				}
				// A dismissed "Finish Update" offer is shown again by a manual check.
				st.bundleGap = ""
				st.gapSeen = ""
			}
			offer := a.offerBundledDaemonUpdate(a.status) || a.hasUpdate()
			if offer && (st.phase == updateIdle || st.phase == updateFailed) {
				st.phase, st.err = updateAvailable, ""
			}
			if err := errors.Join(dErr, appErr); err != nil {
				a.fail("Couldn't check for updates", err)
				return
			}
			if offer {
				a.notifyAwayFromFooter("Update available")
			} else if staleDaemon {
				if allowRetry && st.dismissGen == dismissGen && a.reachable && !a.busyUpdate() && !st.restarting {
					a.checkForUpdatesManualAttempt(false)
					return
				}
				a.notifyWarning("The update check was interrupted. Try again.")
			} else if !checkDaemon {
				a.notifyWarning("Desktop app is up to date. The daemon couldn't be checked.")
			} else if r := st.rel; r.GetAvailable() && a.ignored(r.GetLatestVersion()) {
				// Dismissed while the check ran: the person knows about it.
			} else if a.path == mainPath && !a.showUpdateControl() {
				st.upToDate = true
			} else {
				a.notifySuccess("Masir is up to date")
			}
		})
	})
}

// daemonUpdateAvailable reports whether the daemon and CLI have a newer release that
// this copy may install. A daemon running from the desktop app's bundle is the app's
// copy: only the app updater may replace it. A service or standalone copy is the
// daemon's own to update from the signed release.
func (a *app) daemonUpdateAvailable() bool {
	if a.daemonIsBundled() {
		return false
	}
	return a.daemonReleaseAvailable()
}

// daemonIsBundled reports whether the daemon the app starts or talks to is the app's
// own copy. The path says so even when the daemon predates the status field, which is
// the first update after this change.
func (a *app) daemonIsBundled() bool {
	if a.status != nil && a.status.GetBundled() {
		return true
	}
	// The command executable can be the bundled fallback while an older installed
	// service runs elsewhere. Its status, not the selected CLI, identifies it.
	// Protobuf getters accept nil; unknown status falls through to the path below.
	if a.status.GetServiceInstalled() {
		return false
	}
	p := filepath.ToSlash(a.binary)
	return strings.Contains(p, ".app/Contents/") ||
		strings.Contains(p, "/resources/bin/") || strings.Contains(p, "/Resources/bin/") ||
		strings.Contains(p, "/opt/masir-desktop/bin/") // the .deb and .rpm layout
}

// daemonReleaseAvailable is the release check alone, before deciding which copy (the
// app's bundle or the service) is the one that may install it.
func (a *app) daemonReleaseAvailable() bool {
	rel := a.updates.state.rel
	return rel != nil && rel.GetAvailable() && !a.ignored(rel.GetLatestVersion())
}

// appUpdateCoversDaemon reports whether the only way to update this daemon is the app
// update, because it runs from the app bundle.
func (a *app) appUpdateCoversDaemon() bool {
	return a.daemonIsBundled()
}

// appUpdateAvailable reports whether the signed desktop app has a newer release.
func (a *app) appUpdateAvailable() bool {
	return a.updates.state.app != nil && !a.ignored(a.updates.state.app.Version)
}

// hasUpdate reports whether either side has an update the person has not ignored. A
// bundled daemon's release is shown too: the app update is how it is installed.
func (a *app) hasUpdate() bool {
	if a.updates.state.bundleOffer || a.daemonUpdateAvailable() || a.appUpdateAvailable() || a.packageUpdateAvailable() {
		return true
	}
	// A bundled daemon is updated by the app. Until the app feed has answered for this
	// release, it is still worth showing; once it says the app is current, it isn't.
	return a.appUpdateCoversDaemon() && a.daemonReleaseAvailable() && !a.appFeedAnswered()
}

// updatePartCount counts independent payload downloads. A capable service imports
// its files from the prepared desktop payload; older daemons need a separate archive.
func (a *app) updatePartCount() int {
	if a.daemonUpdateAvailable() && a.appUpdateAvailable() && !a.canShareDesktopUpdate() {
		return 2
	}
	return 1
}

// Both updates must target the same release. Older installed services use the
// signed payload's offline helper after confirmation instead of installing early.
func (a *app) canShareDesktopUpdate() bool {
	return preparedUpdatesEnabled() && a.privileged() &&
		(a.updates.state.rel.GetDesktopImportSupported() || a.status.GetServiceInstalled()) &&
		a.daemonUpdateAvailable() && a.appUpdateAvailable() &&
		sameVersion(a.updates.state.rel.GetLatestVersion(), a.updates.state.app.Version)
}

// daemonPath is a.binary, read on the main thread.
func (a *app) daemonPath() string {
	var p string
	a.post(func() { p = a.binary })
	return p
}

// busy reports whether an update is doing something, so a check must not interrupt it.
func (a *app) busyUpdate() bool {
	switch a.updates.state.phase {
	case updateStarting, updateDownloading, updatePaused, updateVerifying,
		updateInstalling, updateRestarting, updateAppDownloading, updateAppPaused,
		updateAppInstalling, updateAuthorizing, updateReady:
		return true
	}
	return false
}

// updateBlocksPower reports whether an update is at work, so masir can't be turned on or
// off under it. A paused download and an update waiting for "Install Update" only wait for
// the person, who may leave them there for days.
func (a *app) updateBlocksPower() bool {
	switch a.updates.state.phase {
	case updatePaused, updateAppPaused, updateReady:
		return a.updates.state.restarting
	}
	return a.busyUpdate() || a.updates.state.restarting
}

// tunnelToRestore reports whether the tunnel must be back after an install that starts
// now. The switch counts from the click: the daemon's status can be a moment behind.
func (a *app) tunnelToRestore() bool {
	if on, ok := a.pend.power.get(); ok {
		return on // Connect always turns the tunnel on with it
	}
	return a.status.GetTunRunning()
}

// showUpdateControl reports whether the footer and Settings show the control rather than
// the version text.
func (a *app) showUpdateControl() bool {
	if a.updates.state.phase == updateAvailable || a.updates.state.phase == updateFailed {
		return true
	}
	return a.busyUpdate()
}

// startUpdate resolves the desktop release before choosing a coordinated update.
func (a *app) startUpdate() {
	if a.pend.updateChannel.inFlight() {
		return
	}
	if a.updates.state.phase != updateAvailable && a.updates.state.phase != updateFailed {
		return
	}
	if a.serviceBusy || a.updates.state.restarting {
		return
	}
	if !a.readyForLifecycle(a.startUpdate) {
		return
	}
	if a.updates.state.bundleOffer {
		a.startBundledDaemonUpdate()
		return
	}
	if a.flushDeferredChannelInvalidation(true) {
		return
	}
	// The package carries the service's components too, so it goes before the daemon.
	if b := a.updates.state.block; (b == blockPackageDeb || b == blockPackageRpm) && a.packageUpdateAvailable() {
		a.startPackageUpdate()
		return
	}
	// A read-only portable copy can only be replaced by hand; its daemon still updates.
	if a.updates.state.block == blockReadOnly && !a.daemonUpdateAvailable() {
		return
	}
	a.updates.state.installGen++
	a.updates.state.err = ""
	// Resolve the desktop half before touching the running daemon. A click can
	// arrive while the normal foreground feed check is still in flight.
	if appUpdatesEnabled() && a.daemonReleaseAvailable() && !a.appFeedAnswered() &&
		(!a.appUpdateAvailable() || !sameVersion(a.updates.state.app.Version, a.updates.state.rel.GetLatestVersion())) {
		a.updates.state.wantUpdate = true
		a.updates.state.phase = updateStarting
		a.checkAppRelease()
		return
	}
	a.updates.state.parts = a.updatePartCount()
	if a.canShareDesktopUpdate() {
		a.startAppUpdate()
		return
	}
	if a.daemonUpdateAvailable() {
		a.startDaemonUpdate()
		return
	}
	if a.appUpdateAvailable() {
		a.startAppUpdate()
		return
	}
	if a.appUpdateCoversDaemon() {
		// The daemon runs from the app bundle, so the app update is the update. Its
		// feed may still be answering; start it as soon as it does.
		a.updates.state.wantApp = true
		a.updates.state.phase = updateStarting
		a.checkAppRelease() // asks now, whatever the cadence says
	}
}

func (a *app) startDaemonUpdate() {
	if a.serviceBusy || a.updates.state.restarting {
		return
	}
	if !a.readyForLifecycle(a.startDaemonUpdate) {
		return
	}
	a.updates.state.installGen++
	a.updates.state.phase = updateStarting
	a.updates.state.tunWasOn = a.tunnelToRestore()
	client := ""
	if a.cli.installed {
		client = a.cli.path
	}
	root := a.privileged()
	a.async(func() {
		if service.Installed() && !root {
			// The service is the supervisor. Starting a session root daemon here would
			// replace it (launchd doesn't restart a clean exit), so ask the person to
			// start the service instead of quietly taking over.
			a.postUI(func() {
				a.updates.state.phase = updateFailed
				a.updates.state.err = "Start the background service in Settings."
				a.actionError("Update failed", a.updates.state.err)
			})
			return
		}
		ctx, cancel := rpc()
		res, err := a.d.StartUpdate(ctx, &pb.StartUpdateRequest{
			Target: pb.UpdateTarget_UPDATE_TARGET_MASIR, Trigger: "user", ClientBinary: client,
		})
		cancel()
		a.postUI(func() {
			if err != nil {
				a.updates.state.phase = updateFailed
				a.updates.state.err = reportError("Start daemon update", err, "try starting the update again")
				a.actionError("Update failed", a.updates.state.err)
				return
			}
			a.updates.state.job = res.GetJob()
			a.applyJob(a.updates.state.job)
			a.watchDaemonUpdate()
		})
	})
}

// watchDaemonUpdate follows the daemon's job until it ends or the daemon restarts.
// A GUI-initiated watch owns the control; attach-only watches never turn an idle or
// failed stream into an update failure.
func (a *app) watchDaemonUpdate() { a.watchDaemonUpdateFor(false) }

func (a *app) watchDaemonUpdateFor(attach bool) {
	st := &a.updates.state
	if st.watchCancel != nil {
		st.watchCancel()
	}
	st.watchGen++
	gen := st.watchGen
	st.attached = true
	st.attaching = attach
	st.sawJob = false
	ctx, cancel := context.WithCancel(context.Background())
	st.watchCancel = cancel
	a.async(func() {
		stream, err := a.d.WatchUpdate(ctx, &pb.WatchUpdateRequest{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR})
		if err != nil {
			cancel()
			a.postUI(func() {
				if a.updates.state.watchGen != gen {
					return
				}
				a.updates.state.watchCancel = nil
				attaching := a.updates.state.attaching
				a.updates.state.attaching = false
				a.updates.state.sawJob = false
				a.updates.state.attached = false
				if status.Code(err) == codes.Unimplemented {
					a.setUpdateWatchUnsupported(true)
				}
				if a.updates.state.bundleSync || a.updates.state.pkgSync || a.updates.state.appSync {
					return
				}
				if attaching {
					a.offerBundledDaemonUpdate(a.status)
					return // no job to attach to is not a failed update
				}
				a.updates.state.phase = updateFailed
				a.updates.state.err = reportError("Watch daemon update", err, "check the update status again")
				a.actionError("Update failed", a.updates.state.err)
			})
			return
		}
		var recvErr error
		for {
			res, err := stream.Recv()
			if err != nil {
				recvErr = err
				break
			}
			job := res.GetJob()
			a.post(func() {
				if a.updates.state.watchGen != gen {
					return
				}
				phase := a.updates.state.phase
				a.applyJob(job)
				if a.updates.state.phase != phase {
					a.refreshUI() // visibility and the footer key follow the phase
				} else {
					bump(a.uiUpdates)
				}
			})
		}
		cancel()
		a.postUI(func() {
			if a.updates.state.watchGen != gen {
				return
			}
			a.updates.state.watchCancel = nil
			if status.Code(recvErr) == codes.Unimplemented {
				// An older server-streaming daemon reports the missing method on
				// the first Recv, after WatchUpdate itself returned a stream.
				a.setUpdateWatchUnsupported(true)
			}
			a.daemonWatchEnded()
		})
	})
}

// applyJob turns the daemon's job state into the control's phase.
func (a *app) applyJob(job *pb.UpdateJob) {
	if a.updates.state.bundleSync || a.updates.state.pkgSync || a.updates.state.appSync {
		// A desktop update owns the control. A late or unrelated daemon job must
		// not change it or route the pause action to the daemon.
		return
	}
	if a.updates.state.bundleOffer {
		if job == nil || !updateActive(job.GetState()) {
			return
		}
		// An already running CLI/service job takes priority over an idle local offer.
		a.updates.state.bundleOffer = false
		a.updates.state.bundleGap = ""
	}
	if job == nil {
		return
	}
	if a.updates.state.attaching {
		a.updates.state.attaching = false
		if !updateActive(job.GetState()) {
			a.offerBundledDaemonUpdate(a.status)
			return // a finished job from an earlier update is not ours to show
		}
	}
	if a.updates.state.job.GetState() == pb.UpdateState_UPDATE_STATE_PAUSED && job.GetState() != pb.UpdateState_UPDATE_STATE_PAUSED {
		// It goes on, whoever resumed it: masir may have been turned on or off meanwhile.
		a.updates.state.tunWasOn = a.tunnelToRestore()
	}
	a.updates.state.job = job
	if updateActive(job.GetState()) {
		a.updates.state.installGen++
		a.updates.state.sawJob = true
		a.updates.state.wantUpdate = false
	} else if job.GetState() == pb.UpdateState_UPDATE_STATE_FAILED {
		a.updates.state.installGen++
	}
	switch job.GetState() {
	case pb.UpdateState_UPDATE_STATE_CHECKING:
		a.updates.state.phase = updateStarting
	case pb.UpdateState_UPDATE_STATE_DOWNLOADING:
		a.updates.state.phase = updateDownloading
	case pb.UpdateState_UPDATE_STATE_PAUSED:
		a.updates.state.phase = updatePaused
	case pb.UpdateState_UPDATE_STATE_VERIFYING:
		a.updates.state.phase = updateVerifying
	case pb.UpdateState_UPDATE_STATE_INSTALLING:
		a.updates.state.phase = updateInstalling
	case pb.UpdateState_UPDATE_STATE_RESTARTING:
		a.updates.state.phase = updateRestarting
	case pb.UpdateState_UPDATE_STATE_DONE:
		a.daemonAfterInstall(job)
	case pb.UpdateState_UPDATE_STATE_UP_TO_DATE:
		a.daemonFinished()
	case pb.UpdateState_UPDATE_STATE_STOPPED:
		a.updates.state.phase = updateAvailable
		a.updates.state.job = nil
		a.flushDeferredChannelInvalidation(true)
	case pb.UpdateState_UPDATE_STATE_FAILED, pb.UpdateState_UPDATE_STATE_BLOCKED:
		a.updates.state.phase = updateFailed
		a.updates.state.err = ""
		if msg := job.GetError(); msg != "" {
			a.updates.state.err = reportError("Install daemon update", errors.New(msg), "try installing the update again")
		}
		if len(job.GetBlockedRules()) > 0 {
			a.updates.state.err = "Review your rules before installing this version."
		}
		if a.updates.state.err == "" {
			a.updates.state.err = "Try installing the update again."
		}
		a.actionError("Update failed", a.updates.state.err)
	}
}

// daemonWatchEnded handles a watch stream that ended, including the daemon going away
// to restart into the new version. A stream that ends without a job to keep following
// clears the attach flag, so the next status, panel open or focus reattaches for a
// later job started by the CLI.
func (a *app) daemonWatchEnded() {
	st := &a.updates.state
	st.attaching = false
	st.sawJob = false
	st.attached = false
	if st.pkgSync || st.appSync {
		return // the desktop update owns the control and follows the restart itself
	}
	if a.offerBundledDaemonUpdate(a.status) {
		return
	}
	if a.updates.state.phase == updateRestarting && a.updates.state.restarting {
		return // restartDaemon is following the daemon it asked to restart
	}
	if a.updates.state.phase == updateRestarting {
		a.awaitDaemon(a.updates.state.job.GetVersion())
		return
	}
	switch a.updates.state.phase {
	case updateFailed, updateIdle, updateAppDownloading, updateAppPaused, updateAppInstalling:
		return
	case updateAvailable:
		return
	}
	a.updates.state.phase = updateFailed
	a.updates.state.err = "Masir lost track of the update. Check for updates again."
	a.actionError("Update failed", a.updates.state.err)
}

type versionMismatch struct{ want, got string }

func (e *versionMismatch) Error() string {
	return fmt.Sprintf("expected daemon %s, last reported %s", e.want, e.got)
}

var displayVersion = regexp.MustCompile(`^v?[0-9][a-zA-Z0-9.+-]{0,23}$`)

func restartFailure(err error) string {
	if mismatch, ok := err.(*versionMismatch); ok && displayVersion.MatchString(mismatch.want) && displayVersion.MatchString(mismatch.got) {
		recordFailure("Restart after update", err.Error())
		return fmt.Sprintf("Expected version %s, but the daemon last reported %s. Restart Masir.", mismatch.want, mismatch.got)
	}
	return reportError("Restart after update", err, "Masir didn't reconnect. Restart the app")
}

// awaitDaemon waits for the restarted daemon to report the version the update installed,
// and for the tunnel to come back when it was on before the update.
func (a *app) awaitDaemon(version string) {
	tunWasOn := a.updates.state.tunWasOn
	a.async(func() {
		if err := a.waitForDaemonWithTun(version, daemonWaitTimeout, tunWasOn); err != nil {
			msg := restartFailure(err)
			if service.Installed() {
				msg += " You can restore the previous version with masir daemon rollback."
			}
			a.postUI(func() {
				a.updates.state.phase = updateFailed
				a.updates.state.err = msg
				a.actionError("Update failed", a.updates.state.err)
			})
			return
		}
		a.postUI(a.daemonFinished)
	})
}

// waitForDaemon polls until the daemon reports version and, if the tunnel was on
// before the update, has it up again. It never treats a daemon without the tunnel as
// installed.
func (a *app) waitForDaemon(version string, timeout time.Duration) error {
	return a.waitForDaemonWithTun(version, timeout, a.updates.state.tunWasOn)
}

func (a *app) waitForDaemonWithTun(version string, timeout time.Duration, tunWasOn bool) error {
	if timeout <= 0 {
		return errors.New("the daemon didn't come back after the update")
	}
	deadline := time.Now().Add(timeout)
	pollTimeout := min(timeout, 2*time.Second)
	sawVersion := false
	// A cached pre-update version is not evidence of what is running after restart.
	lastVersion := ""
	for {
		ctx, cancel := context.WithTimeout(context.Background(), pollTimeout)
		res, err := a.d.GetStatus(ctx, &pb.GetStatusRequest{})
		cancel()
		if err == nil {
			st := res.GetStatus()
			lastVersion = st.GetVersion()
			// This version or newer: a newer daemon (a service ahead of the app) isn't
			// a failed update; an older or cached one is.
			if version == "" || sameVersion(st.GetVersion(), version) || newerRelease(st.GetVersion(), version) {
				sawVersion = true
				if !tunWasOn || st.GetTunRunning() {
					return nil
				}
			}
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		time.Sleep(min(rem, 500*time.Millisecond))
	}
	if sawVersion {
		return errors.New("the daemon came back without the tunnel; it will be back when masir reconnects")
	}
	if lastVersion != "" && version != "" {
		return &versionMismatch{version, lastVersion}
	}
	return errors.New("the daemon didn't come back after the update")
}

// daemonAfterInstall handles a job that installed without restarting (an older daemon,
// or a target that has no restart step): restart only when the running version differs.
func (a *app) daemonAfterInstall(job *pb.UpdateJob) {
	if a.status != nil && job.GetVersion() != "" && sameVersion(a.status.GetVersion(), job.GetVersion()) {
		a.daemonFinished()
		return
	}
	if job.GetVersion() != "" {
		a.updates.state.tunWasOn = a.status != nil && a.status.GetTunRunning()
		a.restartDaemon(job.GetVersion())
		return
	}
	a.daemonFinished()
}

// daemonFinished moves on to the app update, or back to the version text.
func (a *app) daemonFinished() {
	if a.updates.state.appSync {
		return // the app update already started from the daemon's final job
	}
	a.updates.state.job = nil
	if a.updates.state.channelDirty {
		a.updates.state.phase = updateIdle
		a.flushDeferredChannelInvalidation(true)
		return
	}
	if a.updates.state.rel != nil {
		// Keep the release for the app-only ignore; it is no longer daemon-available.
		rel := proto.Clone(a.updates.state.rel).(*pb.ReleaseInfo)
		rel.Available = false
		rel.IgnoredVersion = ""
		a.updates.state.rel = rel
	}
	if a.appUpdateAvailable() {
		a.startAppUpdate()
		return
	}
	a.updates.state.phase = updateIdle
}

// startAppUpdate prepares the signed desktop update with MyGo. Published builds
// wait for confirmation at the prepared hook, before committing any files. A
// pause cancels the download; a resume starts it again.
func (a *app) startAppUpdate() {
	u := a.updates.state.app
	if u == nil {
		return
	}
	if a.serviceBusy || a.updates.state.restarting {
		return
	}
	if !a.readyForLifecycle(a.startAppUpdate) {
		return
	}
	shared := a.canShareDesktopUpdate()
	legacy := shared && !a.updates.state.rel.GetDesktopImportSupported()
	if shared || a.appUpdateCoversDaemon() {
		// A stopped tunnel during installation must not erase the requirement
		// to restore the tunnel that was running before this attempt.
		a.updates.state.tunWasOn = a.tunnelToRestore()
	}
	a.updates.state.installGen++
	a.updates.state.phase = updateAppDownloading
	a.updates.state.progress, a.updates.state.total = 0, 0
	a.updates.state.appPaused = false
	a.updates.state.appRun++
	run := a.updates.state.appRun
	ctx, cancel := context.WithCancel(context.Background())
	a.updates.state.appCancel = cancel
	waitForInstall := confirmPreparedUpdates()
	a.updates.state.appSync = true
	done := make(chan struct{})
	a.updates.state.appInstallDone = done
	a.async(func() {
		lastPct, lastAt := -1, time.Now()
		progress := func(done, total int64) {
			pct := -1
			if total > 0 {
				pct = int(done * 100 / total)
			}
			if pct == lastPct && time.Since(lastAt) < 100*time.Millisecond {
				return
			}
			lastPct, lastAt = pct, time.Now()
			a.post(func() {
				if run == a.updates.state.appRun && (a.updates.state.phase == updateAppDownloading || a.updates.state.phase == updateVerifying) {
					phase := a.updates.state.phase
					a.updates.state.installGen++
					a.updates.state.phase = updateAppDownloading
					a.updates.state.progress, a.updates.state.total = done, total
					if total > 0 && done >= total {
						a.updates.state.phase = updateAppInstalling
						if waitForInstall {
							a.updates.state.phase = updateVerifying
						}
					}
					if a.updates.state.phase != phase {
						a.refreshUI()
					} else {
						bump(a.uiUpdates)
					}
				}
			})
		}
		var err error
		if shared || waitForInstall {
			err = installPreparedAppUpdate(ctx, u, progress, func(dir string) error {
				if waitForInstall {
					approved := make(chan struct{})
					a.postUI(func() {
						if run == a.updates.state.appRun && !a.updates.state.appPaused {
							a.updates.state.installReady = func() {
								if shared || a.appUpdateCoversDaemon() {
									// The person may have turned masir on or off since the download.
									a.updates.state.tunWasOn = a.tunnelToRestore()
								}
								close(approved)
							}
							a.updates.state.phase = updateReady
						}
					})
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-approved:
					}
				}
				if shared {
					if legacy {
						components, err := desktopComponents(dir)
						if err != nil {
							return err
						}
						// MyGo authenticated the full staged archive before this hook.
						// The helper verifies the signed components again in root staging.
						a.postUI(func() { a.updates.state.phase = updateAuthorizing })
						return installLegacyDesktopComponents(components, u.Version, func() {
							a.postUI(func() { a.updates.state.phase = updateInstalling })
						})
					}
					return importSharedComponents(ctx, a.d, dir, u.Version)
				}
				return nil
			})
		} else {
			err = installAppUpdate(ctx, u, progress)
		}
		cancel()
		close(done)
		a.postUI(func() {
			if run != a.updates.state.appRun {
				return // a pause and resume started a newer attempt
			}
			a.updates.state.appCancel = nil
			a.updates.state.appInstallDone = nil
			a.updates.state.appSync = false
			switch {
			case a.updates.state.appPaused:
				a.updates.state.phase = updateAppPaused
			case err != nil:
				a.updates.state.phase = updateFailed
				a.updates.state.err = reportError("Update app", err, "try installing the update again")
				a.actionError("App update failed", a.updates.state.err)
			default:
				a.updates.state.phase = updateIdle
				// A daemon that runs from the old bundle must restart into the new one
				// before the app relaunches, so the tunnel comes back with this release.
				// If no daemon is running there is nothing to restart: the new app starts
				// one itself.
				// The legacy helper already restarted the service. Always verify its
				// fresh status, even when the cached status matches or it is offline.
				if legacy || ((shared || a.appUpdateCoversDaemon()) && a.reachable && a.status != nil && !sameVersion(a.status.GetVersion(), u.Version)) {
					a.updates.state.relaunchAfterRestart = true
					a.followDaemonRestart(u.Version, !legacy)
					return
				}
				a.updates.state.relaunching = true
				relaunchApp()
			}
		})
	})
}

// confirmInstall commits the payload held by the desktop or package updater.
func (a *app) confirmInstall() {
	st := &a.updates.state
	if st.phase != updateReady || st.installReady == nil || a.serviceBusy || st.restarting {
		return
	}
	install := st.installReady
	st.installReady = nil
	st.phase = updateAppInstalling
	install()
}

// pauseUpdate pauses a daemon download, or cancels the app download until it is resumed.
func (a *app) pauseUpdate() {
	switch a.updates.state.phase {
	case updateDownloading:
		a.async(func() {
			ctx, cancel := rpc()
			res, err := a.d.PauseUpdate(ctx, &pb.PauseUpdateRequest{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR})
			cancel()
			a.postUI(func() {
				if err != nil {
					a.updates.state.phase = updateFailed
					a.updates.state.err = reportError("Pause update", err, "couldn't pause the update. Try again")
					return
				}
				a.applyJob(res.GetJob())
			})
		})
	case updateAppDownloading:
		a.updates.state.appPaused = true
		if a.updates.state.appCancel != nil {
			a.updates.state.appCancel()
			a.updates.state.appCancel = nil
		}
		a.updates.state.phase = updateAppPaused
	}
}

// resumeUpdate continues a paused daemon download, or starts the app download again.
func (a *app) resumeUpdate() {
	if a.serviceBusy || a.updates.state.restarting {
		return
	}
	switch a.updates.state.phase {
	case updatePaused:
		// The person may have turned masir on or off while it was paused.
		a.updates.state.tunWasOn = a.tunnelToRestore()
		a.async(func() {
			ctx, cancel := rpc()
			res, err := a.d.ResumeUpdate(ctx, &pb.ResumeUpdateRequest{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR})
			cancel()
			a.postUI(func() {
				if err != nil {
					a.updates.state.phase = updateFailed
					a.updates.state.err = reportError("Resume update", err, "couldn't resume the update. Try again")
					return
				}
				a.applyJob(res.GetJob())
				if a.updates.state.watchCancel == nil {
					a.watchDaemonUpdate()
				}
			})
		})
	case updateAppPaused:
		if a.updates.state.pkgSync {
			a.startPackageUpdate()
			return
		}
		a.startAppUpdate()
	}
}

// cancelUpdate stops a daemon download and deletes its partial file, or abandons the app
// download and returns to the available button.
func (a *app) cancelUpdate() {
	switch a.updates.state.phase {
	case updateDownloading, updatePaused:
		a.async(func() {
			ctx, cancel := rpc()
			res, err := a.d.StopUpdate(ctx, &pb.StopUpdateRequest{Target: pb.UpdateTarget_UPDATE_TARGET_MASIR})
			cancel()
			a.postUI(func() {
				if err != nil {
					a.updates.state.phase = updateFailed
					a.updates.state.err = reportError("Cancel update", err, "couldn't cancel the update. Try again")
					return
				}
				a.applyJob(res.GetJob())
			})
		})
	case updateAppDownloading, updateAppPaused, updateReady:
		a.updates.state.installReady = nil
		a.updates.state.appRun++
		a.updates.state.appInstallDone = nil
		if a.updates.state.appCancel != nil {
			a.updates.state.appCancel()
			a.updates.state.appCancel = nil
		}
		a.updates.state.phase = updateAvailable
		a.updates.state.appSync = false
		a.updates.state.progress, a.updates.state.total = 0, 0
		if a.updates.state.pkgSync {
			a.updates.state.pkgSync = false
			// Queued now: after the cancelled download ends and before any retry, which
			// would otherwise resume the partial a cancel promised to delete.
			if v := a.updates.state.pkgVersion; v != "" {
				a.pkgSerial(func() func() {
					if root, err := packageCacheDir(); err == nil {
						os.RemoveAll(filepath.Join(root, v))
					}
					return nil
				})
			}
		}
		a.flushDeferredChannelInvalidation(true)
	}
}

// retryUpdate starts the failed side again.
func (a *app) retryUpdate() {
	if a.pend.updateChannel.inFlight() {
		return
	}
	if a.updates.state.phase != updateFailed {
		return
	}
	if a.serviceBusy || a.updates.state.restarting {
		return
	}
	if !a.readyForLifecycle(a.retryUpdate) {
		return
	}
	if a.updates.state.bundleSync {

		a.updates.state.bundleSync = false
		a.updates.state.bundleOffer = true
		a.startBundledDaemonUpdate()
		return
	}
	a.updates.state.phase = updateAvailable
	a.startUpdate()
}

// ignoreUpdate hides this version in the daemon's memory until the next fresh check or
// the next daemon start.
func (a *app) ignoreUpdate() {
	if a.pend.updateChannel.inFlight() {
		return
	}
	if a.updates.state.bundleOffer {
		a.updates.state.bundleOffer = false
		a.updates.state.gapSeen = a.updates.state.bundleGap
		a.updates.state.revealedVersion = ""
		a.updates.state.dismissGen++
		a.updates.state.phase = updateIdle
		return
	}
	if a.updates.state.bundleSync {
		if a.updates.state.phase != updateFailed {
			return
		}
		a.updates.state.bundleSync = false
		a.updates.state.gapSeen = a.updates.state.bundleGap
		a.updates.state.revealedVersion = ""
		a.updates.state.dismissGen++
		a.updates.state.phase = updateIdle
		a.updates.state.err = ""
		return
	}
	if a.updates.state.ignoreBusy {
		return
	}
	if a.flushDeferredChannelInvalidation(true) {
		return
	}
	version := ""
	switch {
	case a.daemonReleaseAvailable():
		version = a.updates.state.rel.GetLatestVersion()
	case a.appUpdateAvailable():
		version = a.updates.state.app.Version
	case a.packageUpdateAvailable():
		// The daemon keeps any version, available or not.
		version = packageTargetVersion(a.updates.state.rel)
	}
	if version == "" {
		return
	}
	channel := normalizeUpdateChannel(a.updates.state.channel)
	a.updates.state.ignoreBusy = true
	a.async(func() {
		ctx, cancel := rpc()
		res, err := a.d.IgnoreUpdate(ctx, &pb.IgnoreUpdateRequest{Version: version, Channel: channel})
		cancel()
		a.postUI(func() {
			a.updates.state.ignoreBusy = false
			if normalizeUpdateChannel(a.updates.state.channel) != channel {
				return
			}
			if err != nil {
				a.fail("Couldn't ignore the update: ", err)
				return
			}
			a.updates.state.revealedVersion = ""
			a.updates.state.dismissGen++
			if res.GetRelease() != nil {
				a.applyRelease(res.GetRelease())
			}
			a.updates.state.phase = updateIdle
		})
	})
}

// updateActive reports whether a job is doing something a UI can show.
func updateActive(s pb.UpdateState) bool {
	switch s {
	case pb.UpdateState_UPDATE_STATE_CHECKING, pb.UpdateState_UPDATE_STATE_DOWNLOADING,
		pb.UpdateState_UPDATE_STATE_PAUSED, pb.UpdateState_UPDATE_STATE_VERIFYING,
		pb.UpdateState_UPDATE_STATE_INSTALLING, pb.UpdateState_UPDATE_STATE_RESTARTING:
		return true
	}
	return false
}

// updatePercent is the download progress, 0 when it isn't known yet.
func (a *app) updatePercent() int {
	var done, total int64
	if a.updates.state.phase == updateAppDownloading || a.updates.state.phase == updateAppPaused {
		done, total = a.updates.state.progress, a.updates.state.total
	} else if a.updates.state.job != nil {
		done, total = a.updates.state.job.GetBytesDone(), a.updates.state.job.GetBytesTotal()
	}
	if total <= 0 {
		return 0
	}
	return int(max(0, min(100, done*100/total)))
}

// downloadLabel is the control's text while a download runs: which part of the update,
// when there are two, and how far along. The control is 42 tw wide and the footer has no
// room to grow it, so the part is a short marker, never a word.
func (a *app) downloadLabel(part int) string {
	if a.updates.state.parts < 2 {
		if pct := a.updatePercent(); pct > 0 {
			return fmt.Sprintf("Downloading %d%%", pct)
		}
		return "Downloading…"
	}
	return fmt.Sprintf("Part %d/2 · %d%%", part, a.updatePercent())
}

// pausedLabel is downloadLabel while the download is paused.
func (a *app) pausedLabel(part int) string {
	if a.updates.state.parts < 2 {
		return fmt.Sprintf("Paused · %d%%", a.updatePercent())
	}
	return fmt.Sprintf("Paused %d/2 · %d%%", part, a.updatePercent())
}

// updateTooltip says what the numbered label cannot: what each part is fetching.
func (a *app) updateTooltip() string {
	if a.updates.state.phase == updateAuthorizing {
		return "Your password is needed to install the update."
	}
	if a.updates.state.phase == updateFailed && a.updates.state.err != "" {
		return a.updates.state.err
	}
	if a.updates.state.bundleOffer && a.updates.state.unitPending && !newerRelease(a.version, a.status.GetVersion()) {
		return "Apply the background service configuration. Administrator permission is required."
	}
	if a.updates.state.bundleOffer {
		return "Finish the update: daemon " + a.status.GetVersion() + " to " + a.version + " from this app. Administrator permission is required; the connection will briefly restart."
	}
	if a.updates.state.bundleSync {
		return "Updating the daemon from this app; the connection will briefly restart"
	}
	if a.updates.state.block == blockReadOnly && a.updates.state.phase == updateAvailable && a.packageUpdateAvailable() && !a.daemonUpdateAvailable() {
		return "Masir can't update itself here: its folder isn't writable. Download the new version from the release page."
	}
	if a.updates.state.parts < 2 {
		return ""
	}
	switch a.updates.state.phase {
	case updateDownloading, updatePaused:
		return "Part 1 of 2: the daemon and the masir command"
	case updateAppDownloading, updateAppPaused:
		return "Part 2 of 2: the Masir app"
	}
	return ""
}

// updateLabel is the text inside the control.
func (a *app) updateLabel() string {
	if a.updates.state.bundleSync && a.updates.state.phase == updateInstalling {
		return "Updating daemon..."
	}
	if a.updates.state.phase == updateAuthorizing {
		return "Enter Password…"
	}
	if a.updates.state.bundleOffer {
		return "Finish Update"
	}
	if a.updates.state.bundleSync && a.updates.state.phase == updateFailed {
		return "Retry"
	}
	switch a.updates.state.phase {
	case updateAvailable:
		return "New Update"
	case updateReady:
		return "Install Update"
	case updateStarting:
		return "Starting..."
	case updateDownloading:
		return a.downloadLabel(1)
	case updatePaused:
		return a.pausedLabel(1)
	case updateVerifying:
		return "Verifying..."
	case updateInstalling:
		return "Installing..."
	case updateRestarting:
		return "Restarting..."
	case updateAppDownloading:
		return a.downloadLabel(2)
	case updateAppPaused:
		return a.pausedLabel(2)
	case updateAppInstalling:
		return "Installing..."
	case updateFailed:
		return "Update failed"
	}
	return ""
}

// restartDaemon asks the daemon to start the binary now on disk: the service or the
// app's watch starts the same process again. It waits for the expected version and the
// tunnel, so a binary that installs but doesn't run is a failure, not a success.
func (a *app) restartDaemon(version string) { a.followDaemonRestart(version, true) }

// Legacy imports restart through the supervisor while elevated; follow their
// result without requesting a second restart or another permission prompt.
func (a *app) followDaemonRestart(version string, request bool) {
	if a.updates.state.restarting || a.serviceBusy {
		return
	}
	if !a.readyForLifecycle(func() { a.followDaemonRestart(version, request) }) {
		return
	}
	a.updates.state.restarting = true
	a.updates.state.phase = updateRestarting
	a.updates.state.err = ""
	packageRestart := a.updates.state.pkgSync
	relaunch := a.updates.state.relaunchAfterRestart
	tunWasOn := a.updates.state.tunWasOn
	a.async(func() {
		if request {
			ctx, cancel := rpc()
			_, err := a.d.Restart(ctx, &pb.RestartRequest{})
			cancel()
			if err != nil { // an older daemon without Restart, or no longer reachable
				ctx, cancel := rpc()
				_, _ = a.d.Shutdown(ctx, &pb.ShutdownRequest{})
				cancel()
			}
		}
		if err := a.waitForDaemonWithTun(version, daemonWaitTimeout, tunWasOn); err != nil {
			msg := restartFailure(err)
			if service.Installed() {
				msg += " You can restore the previous version with masir daemon rollback."
			}
			a.postUI(func() {
				a.updates.state.restarting = false
				a.updates.state.relaunchAfterRestart = false
				a.updates.state.phase = updateFailed
				a.updates.state.err = msg
				a.actionError("Update failed", a.updates.state.err)
				// The package manager already replaced this app: keep running the old
				// one and a retry can only find the new version installed.
				if a.updates.state.pkgSync {
					a.updates.state.pkgSync = false
					a.updates.state.relaunching = true
					relaunchApp()
				}
			})
			return
		}
		// A release can change the service definition (capabilities, sandbox). It asks
		// for permission only when the definition really changed.
		if !packageRestart {
			if err := reconcileUpdatedService(); err != nil {
				log.Printf("service definition: %v", err)
			}
		}
		a.postUI(func() {
			a.updates.state.restarting = false
			// The old daemon's cached release still calls its version outdated.
			// Let the new daemon answer afresh rather than offer that update again.
			a.updates.state.rel = nil
			a.updates.state.lastAttempt = time.Time{}
			a.updates.state.gapSeen = ""
			a.updates.state.bundleSync = false
			a.updates.state.pkgSync = false
			a.updates.state.relaunchAfterRestart = false
			a.updates.state.phase = updateIdle
			if a.updates.state.channelDirty {
				a.flushDeferredChannelInvalidation(!relaunch)
			}
			if relaunch {
				a.updates.state.relaunching = true
				relaunchApp()
			}
		})
	})
}
