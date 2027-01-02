package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	coreanalytics "github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/analytics"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/rulecheck"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/update"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

const (
	// checkEvery is how often the daemon asks GitHub for a new masir release. It only
	// tells UIs; installing waits for StartUpdate. It is also how long an ignored
	// prompt lasts when the daemon isn't restarted: a fresh check makes it show again.
	checkEvery = 24 * time.Hour
	// geoMaxAge is how old the geo files get before the daemon refreshes them itself.
	geoMaxAge = 7 * 24 * time.Hour
	// updateDialLimit bounds connecting for an update, on either path.
	updateDialLimit = 15 * time.Second
)

// The limits of a whole update check, and of a whole geo refresh that the daemon started
// itself: nobody watches that one, and it keeps every other update out. Tests shorten them.
var (
	releaseCheckLimit  = limits.Action
	geoBackgroundLimit = 15 * time.Minute
)

// latestRelease asks GitHub for the newest release, conditionally on the tag this daemon
// already has. Tests replace it.
var latestRelease = update.LatestChannelConditional

type releaseCache struct {
	release *pb.ReleaseInfo
	etag    string
}

// updates holds the daemon's update jobs and what the last release check found per channel.
type updates struct {
	masir, geo  *update.Runner
	cache       map[store.UpdateChannel]*releaseCache // guarded by Server.mu
	installMu   sync.Mutex                            // serialize CLI and geo jobs, including background refreshes
	telemetryOp coreanalytics.Operation               // guarded by Server.mu
	checkMu     sync.Mutex                            // guards checks; never held while GitHub is asked
	checks      map[store.UpdateChannel]*releaseCheck // the check now running for each channel
}

// releaseCheck is one question to GitHub, and everyone who waits for its answer.
type releaseCheck struct {
	ctx     context.Context
	cancel  context.CancelFunc
	waiting int           // guarded by updates.checkMu; the last one to leave cancels
	done    chan struct{} // closed once the answer below is set, and before ctx ends
	info    *pb.ReleaseInfo
	asked   bool
	err     error
}

// errCheckLimit ends a check that reached releaseCheckLimit.
var errCheckLimit error = checkTimeout{}

type checkTimeout struct{}

func (checkTimeout) Error() string   { return failure.CheckTimedOut }
func (checkTimeout) Timeout() bool   { return true } // analytics names it by this
func (checkTimeout) Temporary() bool { return true }

func normalizeChannel(ch store.UpdateChannel) store.UpdateChannel {
	if ch == store.UpdateChannelBeta {
		return store.UpdateChannelBeta
	}
	return store.UpdateChannelStable
}

// peek returns the cache slot for ch without allocating; expects Server.mu held.
func (u *updates) peek(ch store.UpdateChannel) *releaseCache {
	if u == nil || u.cache == nil {
		return nil
	}
	return u.cache[normalizeChannel(ch)]
}

// slot returns the cache slot for ch, creating it if absent; expects Server.mu held.
func (u *updates) slot(ch store.UpdateChannel) *releaseCache {
	ch = normalizeChannel(ch)
	if u.cache == nil {
		u.cache = map[store.UpdateChannel]*releaseCache{}
	}
	rc := u.cache[ch]
	if rc == nil {
		rc = &releaseCache{}
		u.cache[ch] = rc
	}
	return rc
}

func (s *Server) initUpdates(dir string) {
	s.upd = &updates{
		masir: update.NewRunner(pb.UpdateTarget_UPDATE_TARGET_MASIR, s.updateDir(dir, "masir")),
		geo:   update.NewRunner(pb.UpdateTarget_UPDATE_TARGET_GEO, s.updateDir(dir, "geo")),
	}
}

// updateDir is where a download is staged and checked before it is installed. A root
// daemon stages it where only root can write, readable by the user so the CLI can
// install from it: in the user's own directory they could swap the file after it was
// verified. It sits beside the service's own copy of masir, on disk and executable (a
// run directory is often a RAM disk mounted noexec, and the new version is run from here
// to check it before it is installed). If that directory can't be made safely, the empty
// name makes updates fail.
// makePrivilegedUpdateDir creates the protected staging directory for a privileged
// daemon serving uid. Tests replace it to verify the path is never the served user's
// writable configuration directory.
var makePrivilegedUpdateDir = platformPrivilegedUpdateDir

// makePrivilegedUpdateDirFor receives the full identity because Windows has no numeric
// uid and grants the served user's SID read/execute access to the staged release.
var makePrivilegedUpdateDirFor = func(id identity.Identity, target string) (string, error) {
	return makePrivilegedUpdateDir(id.UID, target)
}

func (s *Server) updateDir(configDir, target string) string {
	if filepath.Base(target) != target || target == "" || target == "." || target == ".." {
		log.Printf("updates are off: invalid update target %q", target)
		return ""
	}
	if s.id.Privileged {
		dir, err := makePrivilegedUpdateDirFor(s.id, target)
		if err != nil {
			log.Printf("updates are off: %v", err)
			return ""
		}
		return dir
	}
	// A user daemon writes here. Keep it in its own subdirectory: an older root
	// daemon may have left configDir/updates/<target> owned by root.
	dir := filepath.Join(configDir, "updates", "user", target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("updates are off: %v", err)
		return ""
	}
	return dir
}

// privilegedUpdateDirs lists, outermost first, the directories a root daemon serving uid
// stages target's download in.
func privilegedUpdateDirs(uid int, target string) []string {
	install := service.InstallDir()
	updates := filepath.Join(install, "updates")
	user := filepath.Join(updates, strconv.Itoa(uid))
	return []string{install, updates, user, filepath.Join(user, target)}
}

var directUpdateClient = &http.Client{
	Transport: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: updateDialLimit}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		Proxy:                 nil,
	},
	CheckRedirect: update.CheckSecureRedirect,
}

func (s *Server) clients() (update.Clients, func()) {
	// No overall timeout: a download may rightly take long. Connecting and the first
	// response byte are bounded instead, and update.Clients ends one that brings nothing.
	c := update.Clients{
		Direct:    directUpdateClient,
		UserAgent: "masir/" + Version,
	}
	if !s.xray.Running() {
		return c, func() {}
	}
	// The proxy goes first while it runs, as in the app's updater; see update.Clients.
	c.Rest = &s.updProxyRest
	proxyTr := &http.Transport{
		DialContext:           dialWithin(updateDialLimit, s.xray.Dial),
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		Proxy:                 nil,
	}
	c.Proxy = update.SecureHTTPClient(&http.Client{Transport: proxyTr})
	return c, proxyTr.CloseIdleConnections
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// dialWithin is dial with a limit. Dialing through Xray waits for a change of it that is
// being applied, and heeds no context meanwhile. ctx is left as it is: Xray ties the whole
// connection to it, not only the dial.
func dialWithin(limit time.Duration, dial dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		type result struct {
			conn net.Conn
			err  error
		}
		dialed := make(chan result, 1)
		go func() {
			conn, err := dial(ctx, network, addr)
			dialed <- result{conn, err}
		}()
		timer := time.NewTimer(limit)
		defer timer.Stop()
		var err error
		select {
		case r := <-dialed:
			return r.conn, r.err
		case <-timer.C:
			err = &net.OpError{Op: "dial", Net: network, Err: os.ErrDeadlineExceeded}
		case <-ctx.Done():
			err = ctx.Err()
		}
		go func() { // nobody waits for a late one
			if r := <-dialed; r.conn != nil {
				r.conn.Close()
			}
		}()
		return nil, err
	}
}

// updateProxyChangedLocked puts the proxy first again for update requests when it is no
// longer the one that failed them: another server is selected, its settings changed, or
// Xray has just started. Without it a server picked a moment after a dead one would wait
// out the direct path for the rest of the 30 seconds. Expects s.mu held.
func (s *Server) updateProxyChangedLocked(active subs.Active, started bool) {
	proxy := active.SubscriptionID + "/" + active.ConfigID + "/" +
		subs.Config{Outbound: active.Outbound, Profile: active.Profile}.ContentID()
	if started || proxy != s.updProxy {
		s.updProxyRest.End()
	}
	s.updProxy = proxy
}

func (s *Server) runner(t pb.UpdateTarget) (*update.Runner, error) {
	switch t {
	case pb.UpdateTarget_UPDATE_TARGET_MASIR:
		return s.upd.masir, nil
	case pb.UpdateTarget_UPDATE_TARGET_GEO:
		return s.upd.geo, nil
	}
	return nil, status.Error(codes.InvalidArgument, "target must be masir or geo")
}

func (s *Server) masirTask(force bool, clientBinary, trigger string, deferRestart, includePrereleases bool) update.Task {
	restart := s.restartForUpdate
	if deferRestart {
		restart = nil
	}
	clients, closeClients := s.clients()
	return s.wrapUpdate("masir", force, trigger, func(ctx context.Context, r *update.Reporter) error {
		defer closeClients()
		return update.Masir{
			Clients:            clients,
			Current:            Version,
			Force:              force,
			IncludePrereleases: includePrereleases,
			Binary:             executable(),
			ServiceBinary:      s.serviceBinary(),
			ClientBinary:       s.clientBinary(clientBinary),
			Privileged:         s.id.Privileged,
			WorkDir:            s.updateDir(s.dir, "masir"),
			AssetDir:           s.xray.AssetDir(),
			PreflightGeo:       s.checkWithNewVersionAndGeo,
			Restart:            restart,
		}.Run(ctx, r)
	})
}

// clientBinary accepts the CLI's path only when this daemon has the rights to replace
// it, only root can change it, and it matches the daemon's own executable. Other
// copies are left for the CLI to replace with the user's permission.
func (s *Server) clientBinary(path string) string {
	if !s.id.Privileged || path == "" || s.id.UID < 0 {
		return "" // Windows has no numeric owner to preserve; the CLI elevates itself
	}
	name := filepath.Base(path)
	if name != "masir" && name != "masir.exe" {
		return ""
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || !rootControlled(path) {
		return ""
	}
	trusted := executable()
	if !rootControlled(trusted) || !sameBinary(path, trusted) {
		return ""
	}
	return path
}

// sameBinary accepts only an existing copy of the daemon, not an arbitrary file
// named masir supplied over RPC. Both paths must be root-controlled by the caller.
func sameBinary(a, b string) bool {
	hash := func(path string) ([sha256.Size]byte, error) {
		f, err := os.Open(path)
		if err != nil {
			return [sha256.Size]byte{}, err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return [sha256.Size]byte{}, err
		}
		var sum [sha256.Size]byte
		copy(sum[:], h.Sum(nil))
		return sum, nil
	}
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil || !bi.Mode().IsRegular() || ai.Size() != bi.Size() {
		return false
	}
	ha, err := hash(a)
	if err != nil {
		return false
	}
	hb, err := hash(b)
	return err == nil && ha == hb
}

// geoTask installs fresh geo data, but only after checking that every enabled rule can be
// built with it: an update that would break rules is blocked, and only a user who has
// agreed (disableBroken) gets those rules turned off so it can go ahead.
func (s *Server) geoTask(force bool, trigger string, disableBroken bool) update.Task {
	clients, closeClients := s.clients()
	return s.wrapUpdate("geo", force, trigger, func(ctx context.Context, r *update.Reporter) error {
		defer closeClients()
		if trigger == "background" {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, geoBackgroundLimit)
			defer cancel()
		}
		err := s.geoUpdate(clients, force, disableBroken).Run(ctx, r)
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && !installing(r.Snapshot().State) {
			// The next hourly check goes on from what arrived.
			err = update.Stopped(fmt.Errorf("the background refresh took longer than %s: %w", geoBackgroundLimit, err))
		}
		// Refresh rule problems from the active pair after every run (including a
		// rollback), outside the Xray guard so status never acquires s.mu under it.
		s.recheckRules()
		return err
	})
}

// installing reports whether a job is past its download, where no limit of that applies.
func installing(st pb.UpdateState) bool {
	return st != pb.UpdateState_UPDATE_STATE_CHECKING && st != pb.UpdateState_UPDATE_STATE_DOWNLOADING
}

// geoUpdate builds the geo refresh task. The swap and reload hold xrayMu so a
// concurrent apply/restart cannot read a mixed pair or race Core.Apply.
func (s *Server) geoUpdate(clients update.Clients, force, disableBroken bool) update.Geo {
	return update.Geo{
		Clients:       clients,
		AssetDir:      s.xray.AssetDir(),
		WorkDir:       s.updateDir(s.dir, "geo"),
		Force:         force,
		Preflight:     s.geoPreflight,
		DisableBroken: disableBroken,
		Disable:       s.disableForGeo,
		Reload:        xray.ReloadGeodata,
		LockXray:      s.withXrayLock,
	}
}

// withXrayLock runs fn while Xray apply/restart/close is excluded. The callback must
// not acquire s.mu: applyLocked holds s.mu before acquiring xrayMu.
func (s *Server) withXrayLock(fn func() error) error {
	s.xrayMu.Lock()
	defer s.xrayMu.Unlock()
	return fn()
}

// geoPreflight returns the rules in effect that the staged geo files can't build.
func (s *Server) geoPreflight(geoip, geosite string) []*pb.RuleProblem {
	s.mu.Lock()
	rules := rulesInEffect(s.state)
	s.mu.Unlock()
	return toPBProblems(rulecheck.Check(rules, rulecheck.Data{GeoIP: geoip, GeoSite: geosite}), nil)
}

// disableForGeo turns off the rules a geo update would break, saying why on each.
func (s *Server) disableForGeo(ctx context.Context, problems []*pb.RuleProblem) error {
	byReason := map[string][]string{}
	for _, p := range problems {
		reason := "the updated geo data lacks " + strings.Join(p.Missing, ", ")
		byReason[reason] = append(byReason[reason], p.RuleTag)
	}
	var tagsAll []string
	for _, tags := range byReason {
		tagsAll = append(tagsAll, tags...)
	}
	// One change for all of them: with any still broken, none could be applied.
	return s.change(ctx, "rules disabled for the geo update: "+strings.Join(tagsAll, ", "), func(st *store.State) error {
		for reason, tags := range byReason {
			for _, tag := range tags {
				if err := st.SetRuleEnabled(tag, false, reason); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// recheckRules refreshes the problems status reports, after the geo data changed.
func (s *Server) recheckRules() {
	s.mu.Lock()
	s.ruleProblems = rulecheck.Check(rulesInEffect(s.state), s.geoData())
	s.mu.Unlock()
	s.changes.notify()
}

// wrapUpdate records the start and outcome of every update, including background geo
// refreshes that don't go through StartUpdate.
func (s *Server) wrapUpdate(target string, force bool, trigger string, task update.Task) update.Task {
	if trigger == "" {
		trigger = "api"
	}
	return func(ctx context.Context, r *update.Reporter) error {
		release, err := s.lockUpdate()
		if err != nil {
			return err
		}
		defer release()
		op := coreanalytics.NewOperation("update", trigger)
		ctx = context.WithValue(ctx, operationKey{}, op)
		s.mu.Lock()
		s.upd.telemetryOp = op
		s.mu.Unlock()
		start := op.Started
		s.track("update_started", operationProps(ctx, map[string]any{
			"target":  target,
			"force":   force,
			"trigger": trigger,
		}))
		err = task(ctx, r)
		if ctx.Err() != nil {
			// Paused or stopped: the control RPC records that outcome; this isn't a
			// finished update and shouldn't look like a failure.
			props := operationProps(ctx, map[string]any{"target": target, "outcome": "interrupted", "success": false, "duration_ms": time.Since(start).Milliseconds()})
			s.track("update_attempt_finished", props)
			return err
		}
		job := r.Snapshot()
		state := strings.ToLower(strings.TrimPrefix(job.State.String(), "UPDATE_STATE_"))
		props := map[string]any{
			"target":      target,
			"state":       state,
			"duration_ms": time.Since(start).Milliseconds(),
			"bytes_done":  job.BytesDone,
			"bytes_total": job.BytesTotal,
			"version":     job.Version,
			"trigger":     trigger,
		}
		props = operationProps(ctx, props)
		if err != nil {
			props["success"] = false
			props["outcome"] = "failure"
			s.diagnostic(ctx, "error", "Install "+target+" update", err)
			s.trackError("update_finished", err, props, false)
		} else if job.State == pb.UpdateState_UPDATE_STATE_RESTARTING {
			props["outcome"] = "pending_restart"
			s.track("update_applied", props)
		} else {
			props["success"] = true
			props["outcome"] = "success"
			s.track("update_finished", props)
		}
		return err
	}
}

// restartForUpdate ends the daemon so that main starts the newly installed binary.
func (s *Server) restartForUpdate() {
	if s.analytics != nil && s.upd != nil {
		s.mu.Lock()
		op := s.upd.telemetryOp
		s.mu.Unlock()
		s.analytics.AwaitUpdateRestart(op.ID, Version, s.upd.masir.Snapshot().Version)
	}
	s.Log("info", "restarting into the new version")
	s.TrackDaemonStopped("update")
	s.restart.Store(true)
	s.stopOnce.Do(func() { close(s.stopped) })
}

// RestartRequested reports whether the daemon stopped to start a new version.
func (s *Server) RestartRequested() bool { return s.restart.Load() }

func (s *Server) savedUpdateChannelLocked() store.UpdateChannel {
	return normalizeChannel(s.state.Settings.UpdateChannel)
}

func (s *Server) savedUpdateChannel() store.UpdateChannel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.savedUpdateChannelLocked()
}

func (s *Server) resolveUpdateChannel(reqCh pb.UpdateChannel) (store.UpdateChannel, error) {
	if reqCh == pb.UpdateChannel_UPDATE_CHANNEL_UNSPECIFIED {
		return s.savedUpdateChannel(), nil
	}
	return pbToStoreChannel(reqCh)
}

func (s *Server) CheckUpdate(ctx context.Context, req *pb.CheckUpdateRequest) (*pb.CheckUpdateResponse, error) {
	ch, err := s.resolveUpdateChannel(req.GetChannel())
	if err != nil {
		return nil, err
	}
	info, asked, err := s.checkRelease(ctx, ch, req.GetForce(), time.Duration(req.GetMaxAgeMs())*time.Millisecond)
	if err != nil {
		if ctx.Err() != nil {
			return nil, status.FromContextError(ctx.Err()).Err()
		}
		// The daemon was reached; a release lookup failure is not a transport failure.
		return nil, analytics.RPCError(err)
	}
	// Only a check that GitHub answered is worth recording: an answer from the cache, or
	// a conditional request that found nothing new, is not news. A UI asking every ten
	// minutes would otherwise fill the events with "nothing happened".
	if asked {
		s.track("update_checked", map[string]any{
			"trigger":         "user",
			"channel":         string(ch),
			"available":       info.Available,
			"current_version": info.CurrentVersion,
			"latest_version":  info.LatestVersion,
		})
	}
	return &pb.CheckUpdateResponse{Release: info}, nil
}

// IgnoreUpdate hides the prompt for version until the next fresh check or a daemon
// restart. The update stays available for the CLI and for CheckUpdate.
func (s *Server) IgnoreUpdate(_ context.Context, req *pb.IgnoreUpdateRequest) (*pb.IgnoreUpdateResponse, error) {
	ch, err := s.resolveUpdateChannel(req.GetChannel())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	rc := s.upd.peek(ch)
	if rc == nil || rc.release == nil {
		s.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "no update has been checked yet")
	}
	version := strings.TrimSpace(req.GetVersion())
	if version == "" {
		version = rc.release.LatestVersion
	}
	rc.release.IgnoredVersion = version
	info := proto.Clone(rc.release).(*pb.ReleaseInfo)
	s.mu.Unlock()
	s.changes.notify()
	s.track("update_ignored", map[string]any{"version": version})
	return &pb.IgnoreUpdateResponse{Release: info}, nil
}

// checkRelease returns the release GitHub last named for ch, or a fresh one when force is
// set or the cached one is older than maxAge. maxAge zero means the daily policy, and a
// longer ask is capped at it: a UI may want a fresher answer, never a staler one. A check
// that finds the same release costs a conditional request, and keeps a prompt the person
// hid hidden. A caller that finds a check of ch running takes its answer, which is as fresh
// as one of its own. Nobody waits longer than releaseCheckLimit, or than their own ctx.
// asked is for the caller whose check it was, so that an answer is recorded once.
func (s *Server) checkRelease(ctx context.Context, ch store.UpdateChannel, force bool, maxAge time.Duration) (info *pb.ReleaseInfo, asked bool, err error) {
	ch = normalizeChannel(ch)
	if cached := s.cachedRelease(ch, force, maxAge); cached != nil {
		return cached, false, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	s.upd.checkMu.Lock()
	c := s.upd.checks[ch]
	joined := c != nil
	if !joined {
		// One that ended since may have brought the answer.
		if cached := s.cachedRelease(ch, force, maxAge); cached != nil {
			s.upd.checkMu.Unlock()
			return cached, false, nil
		}
		c = s.startReleaseCheckLocked(ctx, ch)
	}
	c.waiting++
	s.upd.checkMu.Unlock()
	defer func() {
		s.upd.checkMu.Lock()
		defer s.upd.checkMu.Unlock()
		if c.waiting--; c.waiting == 0 {
			c.cancel()
			s.endReleaseCheckLocked(ch, c)
		}
	}()
	answer := func() (*pb.ReleaseInfo, bool, error) {
		if c.err != nil {
			return nil, false, c.err
		}
		return proto.Clone(c.info).(*pb.ReleaseInfo), c.asked && !joined, nil
	}
	select {
	case <-c.done:
		return answer()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	case <-c.ctx.Done():
		select {
		case <-c.done:
			return answer()
		default: // the check itself is stuck on something that heeds no context
			return nil, false, errCheckLimit
		}
	}
}

// startReleaseCheckLocked asks GitHub about ch for everyone who will wait for it: it
// outlives the caller it began with. Expects checkMu held.
func (s *Server) startReleaseCheckLocked(ctx context.Context, ch store.UpdateChannel) *releaseCheck {
	c := &releaseCheck{done: make(chan struct{})}
	c.ctx, c.cancel = context.WithTimeout(context.WithoutCancel(ctx), releaseCheckLimit)
	if s.upd.checks == nil {
		s.upd.checks = map[store.UpdateChannel]*releaseCheck{}
	}
	s.upd.checks[ch] = c
	ask := latestRelease
	go func() {
		defer c.cancel()
		c.info, c.asked, c.err = s.askRelease(c.ctx, ch, ask)
		close(c.done)
		s.upd.checkMu.Lock()
		defer s.upd.checkMu.Unlock()
		s.endReleaseCheckLocked(ch, c)
	}()
	return c
}

// endReleaseCheckLocked lets the next caller begin a new check. Expects checkMu held.
func (s *Server) endReleaseCheckLocked(ch store.UpdateChannel, c *releaseCheck) {
	if s.upd.checks[ch] == c {
		delete(s.upd.checks, ch)
	}
}

// askRelease is one check: it asks GitHub through ask, and keeps the answer for ch.
func (s *Server) askRelease(ctx context.Context, ch store.UpdateChannel, ask func(context.Context, update.Clients, string, string, bool) (*update.Release, string, bool, error)) (info *pb.ReleaseInfo, asked bool, err error) {
	s.mu.Lock()
	var etag string
	if rc := s.upd.peek(ch); rc != nil {
		etag = rc.etag
	}
	s.mu.Unlock()
	op := coreanalytics.NewOperation("release_check", "background")
	parentID := ""
	if parent, ok := ctx.Value(operationKey{}).(coreanalytics.Operation); ok {
		op.Source = parent.Source
		// A parent is one whose own events were sent. CheckUpdate's are not: the app
		// calls it whenever its window opens.
		if ctx.Value(unreportedKey{}) == nil {
			parentID = parent.ID
		}
	}
	s.track("release_check_started", op.Props(""))
	notModified := false
	defer func() {
		outcome := "success"
		if err != nil {
			outcome = "failure"
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			outcome = "cancelled"
		}
		props := op.Props(outcome)
		props["parent_operation_id"] = parentID
		props["conditional"] = etag != ""
		props["channel"] = string(ch)
		if err != nil && outcome != "cancelled" {
			s.trackError("release_check_finished", err, props, false)
		} else {
			if notModified {
				props["http_status"] = 304
			} else if err == nil {
				props["http_status"] = 200
			}
			s.track("release_check_finished", props)
		}
	}()
	clients, closeClients := s.clients()
	defer closeClients()
	rel, freshETag, notModified, err := ask(ctx, clients, update.ReleaseRepo, etag, ch == store.UpdateChannelBeta)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			s.diagnostic(ctx, "warn", "Update check", fmt.Errorf("no answer in time: %w", err))
			err = errCheckLimit
		}
		return nil, false, err
	}
	now := time.Now().UnixMilli()
	s.mu.Lock()
	// Read again: an ignore set while the check was in flight is on the release as it
	// is now, and the answer must keep it.
	rc := s.upd.slot(ch)
	prev := rc.release
	var next *pb.ReleaseInfo
	switch {
	case notModified && prev != nil:
		// GitHub says the release hasn't changed: only when it was checked moves.
		next = proto.Clone(prev).(*pb.ReleaseInfo)
		next.CheckedAtMs = now
		next.Channel = storeToPBChannel(ch)
	case notModified:
		// Nothing was sent to compare with, so nothing can be confirmed. Ask again next
		// time instead of claiming a release we don't have.
		s.mu.Unlock()
		return nil, false, errors.New("GitHub answered a check without a release")
	default:
		next = &pb.ReleaseInfo{
			CurrentVersion:         Version,
			DesktopImportSupported: true,
			LatestVersion:          rel.Tag,
			Available:              update.Newer(rel.Tag, Version),
			Url:                    rel.URL,
			PublishedAtMs:          rel.Published.UnixMilli(),
			CheckedAtMs:            now,
			Channel:                storeToPBChannel(ch),
		}
		// A hidden prompt is for one version. A newer release is news again; the same
		// one stays hidden, so a UI checking often never re-offers an ignored update.
		if prev != nil && sameRelease(prev.LatestVersion, rel.Tag) {
			next.IgnoredVersion = prev.IgnoredVersion
		}
	}
	rc.etag = freshETag
	rc.release = next
	notify := s.savedUpdateChannelLocked() == ch
	out := proto.Clone(next).(*pb.ReleaseInfo)
	s.mu.Unlock()
	if notify {
		s.changes.notify()
	}
	return out, !notModified, nil
}

// sameRelease reports whether two release tags name the same version, with or without a
// leading v.
func sameRelease(a, b string) bool {
	return strings.TrimPrefix(strings.TrimSpace(a), "v") == strings.TrimPrefix(strings.TrimSpace(b), "v")
}

// cachedRelease is the last check for ch when it is younger than maxAge, and force is not set.
func (s *Server) cachedRelease(ch store.UpdateChannel, force bool, maxAge time.Duration) *pb.ReleaseInfo {
	if force {
		return nil
	}
	if maxAge <= 0 || maxAge > checkEvery {
		maxAge = checkEvery
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rc := s.upd.peek(ch)
	if rc == nil || rc.release == nil {
		return nil
	}
	if time.Since(time.UnixMilli(rc.release.CheckedAtMs)) >= maxAge {
		return nil
	}
	return proto.Clone(rc.release).(*pb.ReleaseInfo)
}

// contained is service.Contained, replaceable in tests. An update there would last until the
// container is created again, and then the older masir meets the newer one's data.
var contained = service.Contained

func (s *Server) StartUpdate(_ context.Context, req *pb.StartUpdateRequest) (*pb.StartUpdateResponse, error) {
	r, err := s.runner(req.Target)
	if err != nil {
		return nil, err
	}
	trigger := req.Trigger
	if trigger == "" {
		trigger = "api"
	}
	var task update.Task
	if req.Target == pb.UpdateTarget_UPDATE_TARGET_MASIR {
		if contained() {
			return nil, status.Error(codes.FailedPrecondition, "masir is part of this container's image; update the image instead")
		}
		ch, err := s.resolveUpdateChannel(req.GetChannel())
		if err != nil {
			return nil, err
		}
		task = s.masirTask(req.Force, req.ClientBinary, trigger, req.GetDeferRestart(), ch == store.UpdateChannelBeta)
	} else {
		task = s.geoTask(req.Force, trigger, req.DisableBrokenRules && trigger != "background")
	}
	job, err := r.Start(task)
	if err != nil {
		return nil, jobErr(err)
	}
	s.Log("info", "update started: "+targetName(req.Target))
	return &pb.StartUpdateResponse{Job: job}, nil
}

func (s *Server) PauseUpdate(_ context.Context, req *pb.PauseUpdateRequest) (*pb.PauseUpdateResponse, error) {
	r, err := s.runner(req.Target)
	if err != nil {
		return nil, err
	}
	job, err := r.Pause()
	if err != nil {
		return nil, jobErr(err)
	}
	s.track("update_paused", map[string]any{
		"target":      targetName(req.Target),
		"bytes_done":  job.BytesDone,
		"bytes_total": job.BytesTotal,
	})
	return &pb.PauseUpdateResponse{Job: job}, nil
}

func (s *Server) ResumeUpdate(_ context.Context, req *pb.ResumeUpdateRequest) (*pb.ResumeUpdateResponse, error) {
	r, err := s.runner(req.Target)
	if err != nil {
		return nil, err
	}
	job, err := r.Resume()
	if err != nil {
		return nil, jobErr(err)
	}
	s.track("update_resumed", map[string]any{"target": targetName(req.Target)})
	return &pb.ResumeUpdateResponse{Job: job}, nil
}

func (s *Server) StopUpdate(_ context.Context, req *pb.StopUpdateRequest) (*pb.StopUpdateResponse, error) {
	r, err := s.runner(req.Target)
	if err != nil {
		return nil, err
	}
	job, err := r.Stop()
	if err != nil {
		return nil, jobErr(err)
	}
	s.track("update_stopped", map[string]any{
		"target":      targetName(req.Target),
		"bytes_done":  job.BytesDone,
		"bytes_total": job.BytesTotal,
	})
	return &pb.StopUpdateResponse{Job: job}, nil
}

func (s *Server) WatchUpdate(req *pb.WatchUpdateRequest, stream grpc.ServerStreamingServer[pb.WatchUpdateResponse]) error {
	r, err := s.runner(req.Target)
	if err != nil {
		return err
	}
	ch, stop := r.Watch()
	defer stop()
	for {
		job := r.Snapshot()
		if err := stream.Send(&pb.WatchUpdateResponse{Job: job}); err != nil {
			return err
		}
		if update.Finished(job.State) || job.State == pb.UpdateState_UPDATE_STATE_UNSPECIFIED {
			return nil
		}
		select {
		case <-stream.Context().Done():
			return nil
		case <-s.stopped:
			return nil
		case <-ch:
		}
	}
}

// maintainUpdates checks for new releases daily, and keeps geo data present and fresh.
func (s *Server) maintainUpdates(ctx context.Context) {
	s.maintainUpdatesEvery(ctx, time.Minute, time.Hour)
}

func (s *Server) maintainUpdatesEvery(ctx context.Context, first, every time.Duration) {
	select { // let Xray come up first, so a filtered network can use the proxy
	case <-ctx.Done():
		return
	case <-time.After(first):
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		ch := s.savedUpdateChannel()
		stale := true
		s.mu.Lock()
		if rc := s.upd.peek(ch); rc != nil && rc.release != nil {
			stale = time.Since(time.UnixMilli(rc.release.CheckedAtMs)) >= checkEvery
		}
		s.mu.Unlock()
		if stale { // a check that failed leaves it stale, so the next tick asks again
			if info, _, err := s.checkRelease(ctx, ch, true, 0); err != nil {
				s.diagnostic(ctx, "warn", "Automatic update check", err)
			} else if info.Available {
				s.track("update_checked", map[string]any{
					"trigger":         "background",
					"channel":         string(ch),
					"available":       true,
					"current_version": info.CurrentVersion,
					"latest_version":  info.LatestVersion,
				})
			}
		}
		// A daemon in Masir.app gets its geo data from the app update; writing into the
		// bundle would change a signed app from the inside.
		managedGeo, managedErr := geopack.Managed(s.xray.AssetDir())
		if age, ok := s.geoAge(); managedErr == nil && managedGeo && (!ok || age > geoMaxAge) && !s.upd.geo.Active() && !bundled() {
			if _, err := s.upd.geo.Start(s.geoTask(false, "background", false)); err == nil {
				s.Log("info", "refreshing geo data")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// geoAge is how long ago geosite.dat was written; ok is false when it's missing.
func (s *Server) geoAge() (time.Duration, bool) {
	fi, err := os.Stat(filepath.Join(s.xray.AssetDir(), "geosite.dat"))
	if err != nil {
		return 0, false
	}
	return time.Since(fi.ModTime()), true
}

// serviceBinary is the installed service's copy of masir, if this daemon is privileged
// enough to replace it and it's not the binary already being replaced.
func (s *Server) serviceBinary() string {
	if !s.id.Privileged || !service.Installed() {
		return ""
	}
	p := service.BinaryPath()
	if _, err := os.Stat(p); err != nil || p == executable() {
		return ""
	}
	return p
}

// executable is the running binary, resolved through symlinks so the file itself is
// replaced, not a link to it.
func executable() string {
	p, err := paths.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func jobErr(err error) error {
	switch {
	case errors.Is(err, update.ErrBusy), errors.Is(err, update.ErrNotRunning),
		errors.Is(err, update.ErrNotPaused), errors.Is(err, update.ErrCritical),
		errors.Is(err, update.ErrNotStopped):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return status.Error(codes.Internal, err.Error())
}

func targetName(t pb.UpdateTarget) string {
	if t == pb.UpdateTarget_UPDATE_TARGET_GEO {
		return "geo data"
	}
	return "masir"
}
