package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-core/fileops"
	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	"github.com/Gozargah/Masir/libs/masir-core/service"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Masir is the job that installs a new masir release.
type Masir struct {
	Clients            Clients
	Current            string // the running version
	Force              bool   // install even when not newer
	IncludePrereleases bool   // check beta pre-releases as well as stable releases
	Binary             string // the running masir executable, replaced by the new one
	// ServiceBinary is the system service's own copy of masir, when it's a different
	// file that this (root) daemon may write; it's updated too, so the service doesn't
	// start an old version at the next boot.
	ServiceBinary string
	// ClientBinary is the CLI's own copy, when this daemon is privileged enough to
	// replace it. It's best effort: the CLI finishes the job if this fails.
	ClientBinary string
	// Privileged reports whether this daemon runs with root/Administrator rights, so it
	// may write a client binary owned by that account.
	Privileged bool
	WorkDir    string
	AssetDir   string // active geo directory; empty only for binary-only callers
	// Preflight is given the new, verified binary before anything is replaced. An error
	// stops the update with the running version, and what it runs, untouched: the daemon
	// uses it to ask the new version whether it can start with the user's rules.
	Preflight func(ctx context.Context, stagedBinary string) error
	// PreflightGeo checks the new binary against the pair this update will retain.
	PreflightGeo func(ctx context.Context, stagedBinary, geoDir string) error
	// Restart is called once the new binary is in place; the daemon then exits and
	// starts the new version.
	Restart func()

	// stagedHashes are the hashes of the freshly unpacked, signed archive files.
	// Run fills them so Install can recheck the staged files before preflight and
	// before replacing anything.
	stagedHashes map[string]string
}

func (m Masir) Run(ctx context.Context, r *Reporter) error {
	r.State(pb.UpdateState_UPDATE_STATE_CHECKING)
	if m.Binary == "" {
		return errors.New("masir can't find the binary it runs from, so it can't replace it")
	}
	if m.WorkDir == "" {
		return errors.New("updates are off: there is no safe directory to stage a download")
	}
	// The running binary may live inside the desktop app's bundle. That copy belongs to
	// the app updater: replacing it would break the bundle's signature and let the
	// daemon rewrite itself through a user-writable path. The app update carries the
	// matching daemon instead.
	if insideAppBundle(m.Binary) {
		return errors.New("the running masir is part of the Masir app; update the app, which carries masir")
	}
	rel, err := LatestChannel(ctx, m.Clients, ReleaseRepo, m.IncludePrereleases)
	if err != nil {
		return err
	}
	tag, err := VersionTag(rel.Tag)
	if err != nil {
		return err
	}
	r.Version(tag)
	if !m.Force {
		if !IsRelease(m.Current) {
			return errors.New("this is a development build; install a release, or force the update")
		}
		if !Newer(tag, m.Current) {
			r.State(pb.UpdateState_UPDATE_STATE_UP_TO_DATE)
			return nil
		}
	}

	name := ArchiveName(tag, runtime.GOOS, runtime.GOARCH)
	// Full archives support offline installation and update the executable and geo together.
	assetName := name
	archive, ok := rel.Asset(assetName)
	if !ok {
		return fmt.Errorf("release %s has no build for %s/%s (%s)", tag, runtime.GOOS, runtime.GOARCH, name)
	}
	sums, ok := rel.Asset("checksums.txt")
	if !ok {
		return fmt.Errorf("release %s has no checksums.txt", tag)
	}

	dir := filepath.Join(m.WorkDir, tag)
	if err := prepare(m.WorkDir, tag); err != nil {
		return err
	}
	path := filepath.Join(dir, assetName)
	r.State(pb.UpdateState_UPDATE_STATE_DOWNLOADING)
	r.File(assetName)
	r.Bytes(fileSize(path), archive.Size)
	list, err := fetchSmall(ctx, m.Clients, sums.URL)
	if err != nil {
		return err
	}
	if err := checkSignature(ctx, m.Clients, rel, list); err != nil {
		return err
	}
	want, err := checksum(list, assetName)
	if err != nil {
		return err
	}
	if err := download(ctx, m.Clients, archive.URL, path, r.Add); err != nil {
		return err
	}

	r.State(pb.UpdateState_UPDATE_STATE_VERIFYING)
	if err := verify(path, want); err != nil {
		os.Remove(path) // a fresh download next time
		return err
	}

	if err := r.BeginInstall(); err != nil {
		return err
	}
	staged := filepath.Join(dir, "staged")
	if err := unpack(path, staged); err != nil {
		return err
	}
	hashes, err := stagedFileHashes(staged)
	if err != nil {
		return err
	}
	m.stagedHashes = hashes
	return m.Install(ctx, r, staged)
}

// serviceBinaryPath is the system service's copy of masir — the file whose SELinux
// label decides the domain the daemon starts in. Tests point it at a scratch file.
var serviceBinaryPath = service.BinaryPath

// labelBinary labels a verified replacement before it goes live.
var labelBinary = service.LabelBinary

// EnsureServiceReady checks the service copy before accepting an installed payload.
func (m Masir) EnsureServiceReady() error {
	bin := m.ServiceBinary
	if bin == "" {
		bin = m.Binary
		if bin != serviceBinaryPath() {
			return nil
		}
	}
	return service.EnsureBinaryReady(bin)
}

// Install applies already verified, privately staged release components. Callers must
// authenticate their source before entering this method.
func (m Masir) Install(ctx context.Context, r *Reporter, staged string) error {
	if m.Binary == "" || insideAppBundle(m.Binary) {
		return errors.New("the app updater owns bundled executables; cannot install a service update here")
	}
	if err := r.BeginInstall(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	verifyStaged := func() error {
		if len(m.stagedHashes) == 0 {
			return nil
		}
		for name, want := range m.stagedHashes {
			got, err := fileSHA256(filepath.Join(staged, name))
			if err != nil {
				return fmt.Errorf("verify staged %s: %w", name, err)
			}
			if got != want {
				return fmt.Errorf("the staged %s changed after it was verified; retry the update", name)
			}
		}
		return nil
	}
	r.StagedDir(staged)
	replaceGeo := true
	geoDir := staged
	if m.AssetDir != "" {
		if insideAppBundle(filepath.Join(m.AssetDir, "geoip.dat")) {
			return errors.New("the geo data is inside an app bundle; update the app")
		}
		for _, name := range []string{"geoip.dat", "geosite.dat"} {
			if fileSize(filepath.Join(staged, name)) == 0 {
				return fmt.Errorf("the release archive has no %s", name)
			}
		}
		var err error
		replaceGeo, err = geopack.Managed(m.AssetDir)
		if err != nil {
			return err
		}
		if !replaceGeo {
			if releaseGeoPairMatches(m.AssetDir, staged) {
				// An interrupted install copied the new pair before recording its
				// provenance. Treat it as managed so the metadata is repaired rather
				// than preserving the release pair as custom data forever.
				replaceGeo = true
			} else {
				resume, err := releaseGeoResume(m.AssetDir, staged)
				if err != nil {
					return err
				}
				// A crash after one geo file replaced the previous managed file leaves a
				// mixed pair. Finish the release pair and provenance instead of treating
				// the mixed files as custom and overwriting the real rollback pair.
				replaceGeo = resume
			}
		}
		if !replaceGeo {
			geoDir, err = geopack.NewStaging(staged)
			if err != nil {
				return err
			}
			defer os.RemoveAll(geoDir)
			if err := geopack.CopyRawPair(m.AssetDir, geoDir); err != nil {
				return fmt.Errorf("preserve custom geo: %w", err)
			}
		}
	}
	if err := verifyStaged(); err != nil {
		return err
	}
	if m.Preflight != nil || m.PreflightGeo != nil {
		var err error
		if m.PreflightGeo != nil {
			err = m.PreflightGeo(ctx, filepath.Join(staged, exe("masir")), geoDir)
		} else {
			err = m.Preflight(ctx, filepath.Join(staged, exe("masir")))
		}
		if err != nil {
			var re *RulesError
			if errors.As(err, &re) {
				r.Rules(re.Problems)
			}
			return err
		}
	}
	// Nothing irreversible runs if the staged bytes changed while the new binary was
	// being checked.
	if err := verifyStaged(); err != nil {
		return err
	}
	// Keep data backups beside the active files for service rollback. A failed binary
	// replacement restores the data before returning.
	var rollbackGeo func() error
	if m.AssetDir != "" {
		if replaceGeo {
			managed, err := geopack.Managed(m.AssetDir)
			if err != nil {
				return err
			}
			matchesRelease := managed || releaseGeoPairMatches(m.AssetDir, staged)
			if !matchesRelease {
				matchesRelease, err = releaseGeoResume(m.AssetDir, staged)
				if err != nil {
					return err
				}
			}
			if !matchesRelease {
				return errors.New("geo data changed during update validation; retry without changing the files")
			}
		} else {
			for _, name := range []string{"geoip.dat", "geosite.dat"} {
				a, err := fileSHA256(filepath.Join(m.AssetDir, name))
				if err != nil {
					return err
				}
				b, err := fileSHA256(filepath.Join(geoDir, name))
				if err != nil {
					return err
				}
				if a != b {
					return errors.New("custom geo data changed during update validation; retry")
				}
			}
			// Retrying a desktop commit must not replace rollback backups with an
			// already-installed binary just because custom geo differs from the release.
			if (m.ServiceBinary == "" || m.ServiceBinary == m.Binary) && (m.ClientBinary == "" || m.ClientBinary == m.Binary) {
				if filesEqual(filepath.Join(staged, exe("masir")), m.Binary) {
					// Nothing to replace — but "same bytes" is not "ready": the
					// file an earlier update left behind may still carry the wrong
					// SELinux label, and this success path must not skip the repair.
					if err := m.EnsureServiceReady(); err != nil {
						return err
					}
					if m.Restart != nil {
						r.State(pb.UpdateState_UPDATE_STATE_RESTARTING)
						m.Restart()
					} else {
						r.State(pb.UpdateState_UPDATE_STATE_DONE)
					}
					return nil
				}
			}
		}
		var err error
		rollbackGeo, err = installReleaseGeo(geoDir, m.AssetDir, !replaceGeo)
		if err != nil {
			return err
		}
	}
	if err := verifyStaged(); err != nil {
		if rollbackGeo != nil {
			err = errors.Join(err, rollbackGeo())
		}
		return err
	}
	// A CLI installed elsewhere (the service runs its own copy) updates itself from
	// the staged binary.
	if err := m.installBinaries(filepath.Join(staged, exe("masir"))); err != nil {
		if rollbackGeo != nil {
			err = errors.Join(err, rollbackGeo())
		}
		return err
	}
	if m.Privileged && m.ClientBinary != "" && m.ClientBinary != m.Binary && m.ClientBinary != m.ServiceBinary {
		// The daemon already runs with the rights the CLI's copy needs. Still best
		// effort: the CLI checks content afterwards and finishes it with sudo if needed.
		_ = replaceFile(filepath.Join(staged, exe("masir")), m.ClientBinary)
	}
	if m.Restart != nil {
		r.State(pb.UpdateState_UPDATE_STATE_RESTARTING)
		m.Restart()
	} else {
		// A deferred update leaves the running daemon alone; the GUI starts the new
		// binary on its next launch. DONE says the install is complete, not that this
		// process is about to disappear.
		r.State(pb.UpdateState_UPDATE_STATE_DONE)
	}
	return nil
}

// ArchiveName is a release archive's file name, e.g. masir-cli-darwin-0.2.0-arm64.tar.gz:
// the system, then the version, then the architecture, as every download is named (see
// .goreleaser.yaml, and the desktop app in the release workflow). It holds masir and the
// geo data, so a tarball is a whole install.
func ArchiveName(tag, goos, goarch string) string {
	return archiveName("", tag, goos, goarch)
}

// UpdateArchiveName is the same release's update archive, e.g.
// masir-cli-update-darwin-0.2.0-arm64.tar.gz: the binary-only archive the
// historical updater preferred. Retained to identify legacy assets in compatibility tests.
func UpdateArchiveName(tag, goos, goarch string) string {
	return archiveName("update", tag, goos, goarch)
}

func archiveName(role, tag, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	parts := []string{"masir", "cli"}
	if role != "" {
		parts = append(parts, role)
	}
	parts = append(parts, goos, strings.TrimPrefix(tag, "v"), goarch)
	return strings.Join(parts, "-") + ext
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// Geo is the job that refreshes geosite.dat and geoip.dat.
type Geo struct {
	Clients  Clients
	AssetDir string // where Xray reads geo files from
	WorkDir  string
	Force    bool // download even when the installed files match
	// Reload makes Xray read the new files; on error the old files come back.
	Reload func() error
	// Preflight is shown the verified new files before anything is installed, and
	// returns the enabled rules they can't build. A job that finds any is blocked: the
	// installed data stays, the download is kept, and nothing changes for a running Xray.
	Preflight func(geoip, geosite string) []*pb.RuleProblem
	// DisableBroken says the user agreed to turn those rules off: Disable does that, and
	// the install goes ahead.
	DisableBroken bool
	Disable       func(ctx context.Context, problems []*pb.RuleProblem) error
	// LockXray, when set, runs fn while Xray apply/restart/close cannot interleave.
	// Geo.Run holds it across publishing the active pair and reloading Xray so a
	// concurrent apply never reads a mixed pair. fn must not acquire locks that an
	// apply holds before its own guard (for example s.mu).
	LockXray func(fn func() error) error
}

// geoFiles maps what GeoRepo publishes to the names Xray reads.
var geoFiles = []struct{ remote, local string }{
	{"geosite.dat", "geosite.dat"},
	{"geoip.dat", "geoip.dat"},
}

func (g Geo) Run(ctx context.Context, r *Reporter) error {
	r.State(pb.UpdateState_UPDATE_STATE_CHECKING)
	if g.WorkDir == "" {
		return errors.New("updates are off: there is no safe directory to stage a download")
	}
	if insideAppBundle(filepath.Join(g.AssetDir, "geoip.dat")) {
		return errors.New("the geo data is part of the Masir app; update the app, which carries it")
	}
	if _, err := os.Lstat(filepath.Join(g.AssetDir, geopack.CacheMarker)); err == nil {
		return errors.New("the geo data is bundled with the desktop app; update the app, which carries it")
	}
	withXray := func(fn func() error) error {
		if g.LockXray != nil {
			return g.LockXray(fn)
		}
		return fn()
	}
	if err := withXray(func() error { return RecoverGeo(g.AssetDir) }); err != nil {
		return fmt.Errorf("recover interrupted geo update: %w", err)
	}
	rel, err := Latest(ctx, g.Clients, GeoRepo)
	if err != nil {
		return err
	}
	tag, err := safeDirName(rel.Tag)
	if err != nil {
		return err
	}
	r.Version(tag)

	type file struct {
		asset      Asset
		local, sum string
	}
	var files []file
	upToDate := true
	var total int64
	for _, f := range geoFiles {
		a, ok := rel.Asset(f.remote)
		if !ok {
			return fmt.Errorf("%s release %s has no %s", GeoRepo, tag, f.remote)
		}
		s, ok := rel.Asset(f.remote + ".sha256sum")
		if !ok {
			return fmt.Errorf("%s release %s has no checksum for %s", GeoRepo, tag, f.remote)
		}
		list, err := fetchSmall(ctx, g.Clients, s.URL)
		if err != nil {
			return err
		}
		sum, err := checksum(list, f.remote)
		if err != nil {
			return err
		}
		if have, err := fileSHA256(filepath.Join(g.AssetDir, f.local)); err != nil || have != sum {
			upToDate = false
		}
		files = append(files, file{asset: a, local: f.local, sum: sum})
		total += a.Size
	}
	if upToDate && !g.Force {
		r.State(pb.UpdateState_UPDATE_STATE_UP_TO_DATE)
		return nil
	}

	dir := filepath.Join(g.WorkDir, tag)
	if err := prepare(g.WorkDir, tag); err != nil {
		return err
	}
	var done int64
	for _, f := range files {
		done += fileSize(filepath.Join(dir, f.asset.Name))
	}
	r.State(pb.UpdateState_UPDATE_STATE_DOWNLOADING)
	r.Bytes(done, total)
	for _, f := range files {
		r.File(f.asset.Name)
		if err := download(ctx, g.Clients, f.asset.URL, filepath.Join(dir, f.asset.Name), r.Add); err != nil {
			return err
		}
	}

	r.State(pb.UpdateState_UPDATE_STATE_VERIFYING)
	for _, f := range files {
		if err := verify(filepath.Join(dir, f.asset.Name), f.sum); err != nil {
			os.Remove(filepath.Join(dir, f.asset.Name))
			return err
		}
	}

	if g.Preflight != nil {
		var ip, site string
		for _, f := range files {
			if f.local == "geoip.dat" {
				ip = filepath.Join(dir, f.asset.Name)
			} else {
				site = filepath.Join(dir, f.asset.Name)
			}
		}
		if problems := g.Preflight(ip, site); len(problems) > 0 {
			if !g.DisableBroken || g.Disable == nil {
				r.Blocked(problems) // the verified download stays, for the retry that disables them
				return nil
			}
			if err := g.Disable(ctx, problems); err != nil {
				return fmt.Errorf("turn off the rules the new data can't build: %w", err)
			}
		}
	}

	if err := r.BeginInstall(); err != nil {
		return err
	}
	// Copy every verified file to a temp beside the active files, snapshot the old
	// pair, and mark the swap pending before renaming any active path. A crash at any
	// point leaves either the old pair recoverable or the complete new pair.
	if err := writeGeoMarker(g.AssetDir, geoMarkerPreparing); err != nil {
		_ = cleanupGeoArtifacts(g.AssetDir, true)
		return fmt.Errorf("mark geo update: %w", err)
	}
	for _, f := range files {
		dst := filepath.Join(g.AssetDir, f.local)
		if err := stageGeoFile(filepath.Join(dir, f.asset.Name), dst); err != nil {
			_ = cleanupGeoArtifacts(g.AssetDir, true)
			return fmt.Errorf("stage %s: %w", f.local, err)
		}
	}
	oldExisted := map[string]bool{}
	for _, f := range files {
		dst := filepath.Join(g.AssetDir, f.local)
		existed, err := backupGeoFile(dst)
		if err != nil {
			_ = cleanupGeoArtifacts(g.AssetDir, true)
			return fmt.Errorf("backup %s: %w", f.local, err)
		}
		oldExisted[f.local] = existed
	}
	rollback := func() error {
		var result error
		for _, f := range files {
			dst := filepath.Join(g.AssetDir, f.local)
			if oldExisted[f.local] {
				if err := replaceGeoFile(dst+".old", dst); err != nil {
					result = errors.Join(result, fmt.Errorf("restore %s: %w", f.local, err))
				}
			} else if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
				result = errors.Join(result, fmt.Errorf("remove %s: %w", f.local, err))
			}
		}
		if result != nil {
			// Keep the marker and backups so startup recovery can retry the restore.
			return result
		}
		return cleanupGeoArtifacts(g.AssetDir, true)
	}
	// Publishing the pair, reloading Xray and recording the metadata happen under the
	// caller's Xray guard so an apply/restart sees either the old pair or the new one,
	// never a mixed or half-written pair.
	swap := func() error {
		if err := writeGeoMarker(g.AssetDir, geoMarkerSwap); err != nil {
			_ = cleanupGeoArtifacts(g.AssetDir, true)
			return fmt.Errorf("mark geo install: %w", err)
		}
		for _, f := range files {
			dst := filepath.Join(g.AssetDir, f.local)
			if err := renameGeoFile(dst+".new", dst); err != nil {
				rerr := rollback()
				return fmt.Errorf("install %s: %w", f.local, errors.Join(err, rerr))
			}
		}
		if err := syncDir(g.AssetDir); err != nil {
			rerr := rollback()
			return fmt.Errorf("install geo data: %w", errors.Join(err, rerr))
		}
		if g.Reload != nil {
			if err := g.Reload(); err != nil {
				rerr := rollback()
				_ = g.Reload()
				return fmt.Errorf("Xray rejected the new geo data, so the old files were put back: %w", errors.Join(err, rerr))
			}
		}
		if err := geopack.Record(g.AssetDir); err != nil {
			rerr := rollback()
			if g.Reload != nil {
				_ = g.Reload()
			}
			return errors.Join(err, rerr)
		}
		return nil
	}
	if err := withXray(swap); err != nil {
		return err
	}
	_ = syncFile(filepath.Join(g.AssetDir, geopack.InstalledName))
	_ = syncDir(g.AssetDir)
	// The active pair and its provenance now agree; remove backups and then the marker.
	// If cleanup is interrupted, RecoverGeo keeps the consistent active pair.
	_ = cleanupGeoArtifacts(g.AssetDir, true)
	_ = os.RemoveAll(g.WorkDir)
	r.State(pb.UpdateState_UPDATE_STATE_DONE)
	return nil
}

// prepare makes workDir/tag and deletes downloads of other versions.
func prepare(workDir, tag string) error {
	if entries, err := os.ReadDir(workDir); err == nil {
		for _, e := range entries {
			if e.Name() != tag {
				os.RemoveAll(filepath.Join(workDir, e.Name()))
			}
		}
	}
	dir := filepath.Join(workDir, tag)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.Chmod(dir, 0o755) // whatever the umask: the CLI installs from here
}

// unpack extracts the executable and bundled geo data from a verified release archive.
func unpack(archive, dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	want := map[string]bool{exe("masir"): true, "geoip.dat": true, "geosite.dat": true}
	found := map[string]bool{}
	extract := func(name string, r io.Reader) error {
		base := filepath.Base(name)
		if !want[base] {
			return nil
		}
		if found[base] {
			return fmt.Errorf("duplicate release file %s", base)
		}
		found[base] = true
		mode := os.FileMode(0o644)
		if base == exe("masir") {
			mode = 0o755
		}
		f, err := os.OpenFile(filepath.Join(dir, base), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, io.LimitReader(r, 512<<20)); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	}

	if strings.HasSuffix(archive, ".zip") {
		zr, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer zr.Close()
		for _, f := range zr.File {
			if !f.Mode().IsRegular() {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			err = extract(f.Name, rc)
			rc.Close()
			if err != nil {
				return err
			}
		}
	} else {
		f, err := os.Open(archive)
		if err != nil {
			return err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			if h.Typeflag == tar.TypeReg {
				if err := extract(h.Name, tr); err != nil {
					return err
				}
			}
		}
	}
	if !found[exe("masir")] {
		return errors.New("the release archive has no masir binary")
	}
	return nil
}

// insideAppBundle reports whether path resolves into the desktop app's bundle: a macOS
// .app, or the resources/bin folder the app ships on Windows and Linux. The bundle is
// the app updater's to replace; a daemon or CLI that rewrites a file inside it breaks its
// signature and turns a user-writable directory into a root-owned update channel.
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

// installBinaries prepares a separate service copy before changing the primary
// binary. A label failure leaves both live inodes and their backups untouched.
func (m Masir) installBinaries(src string) error {
	var serviceTemp string
	if m.ServiceBinary != "" && m.ServiceBinary != m.Binary {
		// Best effort if the daemon cannot write the service directory. The CLI
		// checks the service copy afterwards and can retry with elevation.
		if tmp, err := prepareReplacement(src, m.ServiceBinary); err == nil {
			serviceTemp = tmp
			defer os.Remove(tmp)
			if err := labelBinary(tmp); err != nil {
				return fmt.Errorf("label replacement for %s: %w", m.ServiceBinary, err)
			}
		}
	}
	tmp, err := prepareReplacement(src, m.Binary)
	if err != nil {
		return fmt.Errorf("prepare %s: %w", m.Binary, err)
	}
	defer os.Remove(tmp)
	isService := m.Binary == serviceBinaryPath()
	if isService {
		if err := labelBinary(tmp); err != nil {
			return fmt.Errorf("label replacement for %s: %w", m.Binary, err)
		}
	}
	if err := publishReplacement(tmp, m.Binary); err != nil {
		return fmt.Errorf("install %s: %w", m.Binary, err)
	}
	if isService {
		service.RememberBinaryLabel(m.Binary)
	}
	if serviceTemp != "" {
		if err := publishReplacement(serviceTemp, m.ServiceBinary); err == nil {
			service.RememberBinaryLabel(m.ServiceBinary)
		}
	}
	return nil
}

func replaceFile(src, dst string) error {
	tmp, err := prepareReplacement(src, dst)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return publishReplacement(tmp, dst)
}

// prepareReplacement copies and verifies the new inode in the destination directory.
func prepareReplacement(src, dst string) (string, error) {
	if insideAppBundle(dst) {
		return "", fmt.Errorf("%s is inside an app bundle, which the app updater owns", dst)
	}
	tmp := dst + ".new"
	want, err := copyFileHashed(src, tmp, 0o755)
	if err != nil {
		return "", err
	}
	got, err := fileSHA256(tmp)
	if err != nil || got != want {
		os.Remove(tmp)
		if err != nil {
			return "", err
		}
		return "", errors.New("the installed copy doesn't match the verified download")
	}
	preserveOwner(tmp, dst)
	return tmp, nil
}

// publishReplacement saves the rollback copy, then atomically replaces the
// live inode on Unix. Windows first moves the running executable out of the way.
// Retrying the same verified replacement over an already-identical destination keeps
// the original rollback copy instead of overwriting it with incoming bytes.
func publishReplacement(tmp, dst string) error {
	if filesEqual(tmp, dst) {
		os.Remove(tmp)
		applyFileIcon(dst)
		return nil
	}
	if fi, err := os.Stat(dst); err == nil && fi.Mode().IsRegular() {
		if err := copyFile(dst, dst+".previous", 0o600); err != nil {
			return fmt.Errorf("save the previous %s: %w", dst, err)
		}
	}
	if runtime.GOOS == "windows" {
		return publishWindowsReplacement(tmp, dst, fileops.Rename, os.Remove, applyFileIcon)
	}
	if err := fileops.Rename(tmp, dst); err != nil {
		return err
	}
	applyFileIcon(dst)
	return nil
}

// publishWindowsReplacement moves the running executable aside, then replaces it. A
// failed replacement restores the old executable so the live path is never missing.
func publishWindowsReplacement(tmp, dst string, rename func(string, string) error, remove func(string) error, apply func(string)) error {
	old := dst + ".old"
	if err := remove(old); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale %s: %w", old, err)
	}
	moved := false
	if err := rename(dst, old); err != nil {
		if !os.IsNotExist(err) {
			return err
		}
	} else {
		moved = true
	}
	if err := rename(tmp, dst); err != nil {
		if moved {
			if restoreErr := rename(old, dst); restoreErr != nil {
				return errors.Join(err, fmt.Errorf("restore %s: %w", dst, restoreErr))
			}
		}
		return err
	}
	apply(dst)
	return nil
}

// copyFile writes src to a new file at dst. dst may sit in a directory its user controls,
// so it is created exclusively (never following a link planted there) and given its mode
// through the open file, not the path.
func stagedFileHashes(staged string) (map[string]string, error) {
	hashes := map[string]string{}
	for _, name := range []string{exe("masir"), "geoip.dat", "geosite.dat"} {
		path := filepath.Join(staged, name)
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		sum, err := fileSHA256(path)
		if err != nil {
			return nil, err
		}
		hashes[name] = sum
	}
	return hashes, nil
}

// filesEqual reports whether a and b are regular files with identical bytes.
func filesEqual(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil || !ai.Mode().IsRegular() {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil || !bi.Mode().IsRegular() || ai.Size() != bi.Size() {
		return false
	}
	ha, err := fileSHA256(a)
	if err != nil {
		return false
	}
	hb, err := fileSHA256(b)
	if err != nil {
		return false
	}
	return ha == hb
}

func copyFile(src, dst string, mode os.FileMode) error {
	_, err := copyFileHashed(src, dst, mode)
	return err
}

func copyFileHashed(src, dst string, mode os.FileMode) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	os.Remove(dst) // a stale copy, or a link: removing it doesn't touch what it points to
	out, err := geopack.CreateInstalledFile(dst, mode)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(out, io.TeeReader(in, h)); err != nil {
		out.Close()
		os.Remove(dst)
		return "", err
	}
	if err := out.Chmod(mode); err != nil {
		out.Close()
		os.Remove(dst)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
