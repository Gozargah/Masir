// Package subs fetches, parses and stores xray subscriptions, one JSON file each.
package subs

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

const (
	DefaultInterval = 12 * time.Hour
	checkEvery      = 5 * time.Minute
	latencyWorkers  = 8
	latencyTimeout  = 8 * time.Second
)

// retryDelays is how long to wait after each failed refresh in a row; the last one repeats.
// The first are short because the network may just not be up yet, as when a laptop wakes.
// A variable for tests.
var retryDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute}

var (
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")
	ErrInvalid  = errors.New("invalid argument")
	ErrFetch    = errors.New("fetch failed")
	ErrChanged  = errors.New("changed since it was opened")
)

// ErrSilent is ErrFetch for a provider that didn't answer within the fetch's limit.
var ErrSilent error = silentError{}

type silentError struct{}

func (silentError) Error() string { return failure.ProviderSilent }
func (silentError) Is(target error) bool {
	return target == ErrFetch || target == context.DeadlineExceeded
}

type Subscription struct {
	// Sources stores each imported document once; configs reference its hash.
	Sources                 map[string]json.RawMessage `json:"sources,omitempty"`
	ID                      string                     `json:"id"`
	Name                    string                     `json:"name"`
	URL                     string                     `json:"url"`
	CustomIntervalMinutes   uint32                     `json:"customIntervalMinutes,omitempty"` // 0 means automatic
	ProviderIntervalMinutes uint32                     `json:"providerIntervalMinutes,omitempty"`
	CreatedAt               time.Time                  `json:"createdAt"`
	UpdatedAt               time.Time                  `json:"updatedAt,omitzero"` // last successful fetch
	CheckedAt               time.Time                  `json:"checkedAt,omitzero"` // last attempt
	LastError               string                     `json:"lastError,omitempty"`
	Usage                   *Usage                     `json:"usage,omitempty"`
	Configs                 []Config                   `json:"configs"`
	// Skipped lists the servers of the last fetch that masir can't use, up to a limit;
	// SkippedCount counts all of them.
	Skipped      []Skipped `json:"skipped,omitempty"`
	SkippedCount int       `json:"skippedCount,omitempty"`

	// Reordered says Configs is in the order the user gave them, not the provider's
	// (order.go). It is set on what the manager returns; what it saves has the provider's.
	Reordered bool `json:"-"`

	// revision advances in this process whenever a fetch replaces the configs or the URL
	// changes, so an out-of-lock fetch cannot overwrite a newer one. A failed refresh or a
	// new name leaves it alone: neither makes a fetch that is still running out of date.
	revision uint64
}

type Latency struct {
	Ms       int64     `json:"ms,omitempty"`
	Error    string    `json:"error,omitempty"`
	TestedAt time.Time `json:"testedAt"`
}

// Active is the config selected as the proxy. Outbound is a copy, so the proxy keeps
// working when the subscription drops the config or is removed. Name lets a refresh
// find its replacement when the provider rotates the server's settings.
type Active struct {
	SubscriptionID string           `json:"subscriptionId"`
	ConfigID       string           `json:"configId"`
	Name           string           `json:"name"`
	Outbound       json.RawMessage  `json:"outbound,omitempty"`
	Profile        *OutboundProfile `json:"profile,omitempty"`
}

// Active stores a self-contained copy of this subscription selection.
func (c Config) Active(subscriptionID string) Active {
	return Active{SubscriptionID: subscriptionID, ConfigID: c.ID, Name: c.Name, Outbound: c.Outbound, Profile: c.Profile}
}

// Interval is how often the subscription refreshes: custom, else the provider's, else the default.
// interval is how often s refreshes: its own interval if it has one, else def (the
// user's setting). The provider's suggested interval is kept for display only.
// fetchTimeout bounds the whole fetch of one subscription, whoever asked for it: directly,
// through the proxy, and parsing. Refreshes run in parallel, so one dead provider never
// holds up the others. A variable for tests.
var fetchTimeout = limits.Action

// directTimeout is how long the direct attempt is alone. A blocked provider often just never
// answers, so after this the proxy tries beside it. A variable for tests.
var directTimeout = 10 * time.Second

// applyWait is how long an edit or a refresh waits for what it saved to run before it
// answers. Xray can take longer than the client waits, and then something that is saved
// would be reported as failed. A variable for tests.
var applyWait = limits.Grace / 2

func (s *Subscription) interval(def time.Duration) time.Duration {
	if s.CustomIntervalMinutes > 0 {
		return time.Duration(s.CustomIntervalMinutes) * time.Minute
	}
	return def
}

// due reports whether s should refresh now. retryAt is when a failed one gets its next try;
// it is zero when this process hasn't seen it fail.
func (s *Subscription) due(now time.Time, def time.Duration, retryAt time.Time) bool {
	if s.Local() {
		return false // nothing to fetch
	}
	last := cmp.Or(s.CheckedAt, s.CreatedAt)
	if s.LastError != "" && !now.Before(cmp.Or(retryAt, last.Add(retryDelays[0]))) {
		return true
	}
	return now.Sub(last) >= s.interval(def)
}

func (s *Subscription) config(id string) (Config, bool) {
	for _, c := range s.Configs {
		if c.ID == id {
			return c, true
		}
	}
	return Config{}, false
}

type cachedSub struct {
	fi     os.FileInfo
	sub    *Subscription
	byID   map[string]int
	byName map[string]int
}

func newCachedSub(fi os.FileInfo, s *Subscription) *cachedSub {
	byID := make(map[string]int, len(s.Configs))
	byName := make(map[string]int, len(s.Configs))
	for i := range s.Configs {
		c := &s.Configs[i]
		if _, exists := byID[c.ID]; !exists {
			byID[c.ID] = i
		}
		if c.Name != "" {
			if _, exists := byName[c.Name]; !exists {
				byName[c.Name] = i
			}
		}
	}
	return &cachedSub{fi: fi, sub: s, byID: byID, byName: byName}
}

func sameFileStat(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func cloneSub(s *Subscription) *Subscription {
	cp := *s
	cp.Configs = slices.Clone(s.Configs)
	return &cp
}

// refreshFailure counts a subscription's failed refreshes in a row.
type refreshFailure struct {
	count   int
	retryAt time.Time
}

type Manager struct {
	interval   atomic.Int64 // default refresh interval (a time.Duration); 0 means DefaultInterval
	dir        string
	activePath string
	direct     *http.Client
	viaProxy   *http.Client

	mu          sync.RWMutex // serializes read-modify-write of the files and cache; never held across a fetch
	subCache    map[string]*cachedSub
	activeFI    os.FileInfo
	activeCache Active
	activeKnown bool
	failures    map[string]refreshFailure // by subscription ID; only since this process started
	wake        chan struct{}             // a failure was planned that Run may be sleeping past

	// Log reports background activity. OnChange runs after a subscription's configs
	// change or it's removed, so whoever pins configs can rebuild. OnRefresh runs in its
	// place, if set, after scheduled refreshes that all brought the servers there were.
	// All are optional and set before Run; OnChange and OnRefresh are called without the
	// manager's lock held.
	Log        func(level, msg string)
	Diagnostic func(context.Context, string, string, error)
	OnChange   func(ctx context.Context)
	OnRefresh  func(ctx context.Context)
	// OnPanic takes a panic that no caller is left to take: of an apply that outlasted its
	// answer, or of Run. It is called while recovering, so the stack still shows where it was.
	// Without it the panic goes on.
	OnPanic           func(ctx context.Context, where string, value any)
	BuildProbeProfile func(Config) ([]byte, error)
	// ProbeDNS returns the plain DNS servers that latency tests ask while the TUN runs.
	ProbeDNS func() []string

	now func() time.Time
}

// NewManager stores subscriptions in dir and the selection in activePath. A fetch that
// fails directly is retried through proxyDial, if given.
func NewManager(dir, activePath string, proxyDial func(ctx context.Context, network, addr string) (net.Conn, error)) (*Manager, error) {
	if err := userfs.MkdirAll(dir); err != nil {
		return nil, err
	}
	// The clients have no limit of their own: download has one for all it does.
	m := &Manager{
		dir:        dir,
		activePath: activePath,
		direct:     &http.Client{},
		subCache:   make(map[string]*cachedSub),
		failures:   make(map[string]refreshFailure),
		wake:       make(chan struct{}, 1),
		now:        time.Now,
	}
	if proxyDial != nil {
		m.viaProxy = &http.Client{Transport: &http.Transport{DialContext: proxyDial}}
	}
	m.removeLeftovers()
	return m, nil
}

// removeLeftovers deletes what a crash during a save left behind: a hidden copy of a
// subscription or of the selection that outlives what it was a copy of.
func (m *Manager) removeLeftovers() {
	userfs.RemoveLeftovers(m.dir, func(target string) bool {
		id, ok := strings.CutSuffix(target, ".json")
		return ok && validID(id)
	})
	// The selection is saved in a folder that other files are saved in too, by writers
	// that may be at work: only its own copies are this manager's to delete.
	active := filepath.Base(m.activePath)
	userfs.RemoveLeftovers(filepath.Dir(m.activePath), func(target string) bool { return target == active })
}

func (m *Manager) List() ([]Subscription, error) {
	out, _, err := m.ListWithErrors()
	return out, err
}

// ListWithErrors returns the loadable subscriptions and the IDs of subscription
// files that could not be loaded. A failed file is omitted from the list but
// named in failedIDs, so callers do not mistake a load error for a removal.
// They come in the order the user gave them, new ones last, and so do their servers.
func (m *Manager) ListWithErrors() ([]Subscription, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	saved, err := m.readOrder()
	if err != nil {
		m.log("warn", err.Error()) // the order is not worth losing the list for
	}
	return m.listLocked(saved)
}

// ListAsProvided is ListWithErrors with each provider's servers in the provider's order.
func (m *Manager) ListAsProvided() ([]Subscription, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listAsProvided()
}

func (m *Manager) listAsProvided() ([]Subscription, []string, error) {
	saved, err := m.readOrder()
	if err != nil {
		m.log("warn", err.Error())
	}
	saved.Servers = nil
	return m.listLocked(saved)
}

// listLocked is ListWithErrors with m.mu held, in the order saved.
func (m *Manager) listLocked(saved savedOrder) ([]Subscription, []string, error) {
	entries, err := userfs.ReadDir(m.dir)
	if err != nil {
		return nil, nil, err
	}
	out := make([]Subscription, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	var failed []string
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !validID(id) {
			continue // temp files and strays
		}
		seen[id] = struct{}{}
		cs, err := m.loadCached(id)
		if err != nil {
			m.log("warn", fmt.Sprintf("skipping subscription %s: %v", id, err))
			failed = append(failed, id)
			continue
		}
		s := cloneSub(cs.sub)
		saved.arrange(s)
		out = append(out, *s)
	}
	for id := range m.subCache {
		if _, ok := seen[id]; !ok {
			delete(m.subCache, id)
		}
	}
	sortSaved(out, saved.Subscriptions)
	slices.Sort(failed)
	return out, failed, nil
}

func (m *Manager) Get(id string) (*Subscription, error) {
	if !validID(id) {
		return nil, fmt.Errorf("subscription %q: %w", id, ErrNotFound)
	}
	if cs, ok := m.getCachedRead(id); ok {
		m.mu.RLock()
		defer m.mu.RUnlock()
		return m.arranged(cs.sub), nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cs, err := m.loadCached(id)
	if err != nil {
		return nil, err
	}
	return m.arranged(cs.sub), nil
}

func (m *Manager) Config(subID, configID string) (Config, error) {
	if !validID(subID) {
		return Config{}, fmt.Errorf("subscription %q: %w", subID, ErrNotFound)
	}
	if cs, ok := m.getCachedRead(subID); ok {
		if idx, found := cs.byID[configID]; found {
			return cs.sub.Configs[idx], nil
		}
		return Config{}, fmt.Errorf("config %q: %w", configID, ErrNotFound)
	}
	m.mu.Lock()
	cs, err := m.loadCached(subID)
	m.mu.Unlock()
	if err != nil {
		return Config{}, err
	}
	if idx, found := cs.byID[configID]; found {
		return cs.sub.Configs[idx], nil
	}
	return Config{}, fmt.Errorf("config %q: %w", configID, ErrNotFound)
}

// Add fetches rawURL and saves the subscription only if that works.
func (m *Manager) Add(ctx context.Context, rawURL, name string, customIntervalMinutes uint32) (*Subscription, error) {
	u, err := checkURL(rawURL)
	if err != nil {
		return nil, err
	}
	if err := m.checkUniqueURL(u, ""); err != nil {
		return nil, err
	}
	f, configs, err := m.download(ctx, u)
	if err != nil {
		return nil, err
	}

	now := m.now()
	s := &Subscription{
		ID:                    newID(),
		Name:                  cmp.Or(CleanText(name), f.title, hostOf(u)),
		URL:                   u,
		CustomIntervalMinutes: customIntervalMinutes,
		CreatedAt:             now,
		CheckedAt:             now,
	}
	s.applyFetch(f, configs, now)

	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err // the person cancelled as the answer came
	}
	// Again: another call may have saved the same URL during the download.
	if err := m.checkUniqueURLLocked(u, ""); err != nil {
		return nil, err
	}
	if err := m.save(s); err != nil {
		return nil, err
	}
	m.log("info", fmt.Sprintf("subscription added: %s (%d configs)", s.Name, len(s.Configs)))
	return s, nil
}

// Alter changes the given fields. A new URL is fetched first and rejected if that fails.
func (m *Manager) Alter(ctx context.Context, id string, name, rawURL *string, customIntervalMinutes *uint32) (*Subscription, error) {
	cur, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	if cur.Local() {
		return nil, errLocalSubscription
	}
	var (
		newURL  string
		f       fetched
		configs []Config
	)
	if rawURL != nil {
		if newURL, err = checkURL(*rawURL); err != nil {
			return nil, err
		}
		if newURL == cur.URL {
			newURL = ""
		} else {
			if err := m.checkUniqueURL(newURL, id); err != nil {
				return nil, err
			}
			if f, configs, err = m.download(ctx, newURL); err != nil {
				return nil, err
			}
		}
	}
	if name != nil && CleanText(*name) == "" {
		return nil, fmt.Errorf("name can't be empty: %w", ErrInvalid)
	}

	m.mu.Lock()
	s, err := m.load(id)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if name != nil {
		s.Name = CleanText(*name)
	}
	if customIntervalMinutes != nil {
		s.CustomIntervalMinutes = *customIntervalMinutes
	}
	if newURL != "" {
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			return nil, err // the person cancelled as the answer came
		}
		// Again: another call may have saved the same URL during the download.
		if err := m.checkUniqueURLLocked(newURL, id); err != nil {
			m.mu.Unlock()
			return nil, err
		}
		s.URL = newURL
		s.CheckedAt = m.now()
		s.applyFetch(f, configs, s.CheckedAt)
		s.revision++
		delete(m.failures, id)
	}
	err = m.save(s)
	if err == nil && newURL != "" {
		m.keepServerOrder(s)
	}
	view := m.arranged(s)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if newURL != "" {
		m.configsChanged(context.WithoutCancel(ctx), s, true)
	}
	return view, nil
}

// Remove deletes the subscription. A selected config from it keeps running from its copy.
func (m *Manager) Remove(ctx context.Context, id string) error {
	if !validID(id) {
		return fmt.Errorf("subscription %q: %w", id, ErrNotFound)
	}
	m.mu.Lock()
	err := userfs.Remove(m.path(id))
	delete(m.subCache, id)
	delete(m.failures, id)
	if err == nil {
		m.forgetOrder(id)
	}
	m.mu.Unlock()
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("subscription %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return err
	}
	m.changed(ctx)
	return nil
}

// Find returns the config with configID, or else one with the same name: the
// provider rotated that server's settings, which changes its ID.
func (m *Manager) Find(subID, configID, name string) (Config, bool) {
	if !validID(subID) {
		return Config{}, false
	}
	cs, ok := m.getCachedRead(subID)
	if !ok {
		m.mu.Lock()
		var err error
		cs, err = m.loadCached(subID)
		m.mu.Unlock()
		if err != nil {
			return Config{}, false
		}
	}
	if idx, found := cs.byID[configID]; found {
		return cs.sub.Configs[idx], true
	}
	// Local IDs never rotate: a missing one was deleted, and another server that happens
	// to share its name must not take over its rules.
	if name == "" || cs.sub.Local() {
		return Config{}, false
	}
	if idx, found := cs.byName[name]; found {
		return cs.sub.Configs[idx], true
	}
	return Config{}, false
}

// Update re-fetches now. On failure the old configs stay and LastError records why.
func (m *Manager) Update(ctx context.Context, id string) (*Subscription, error) {
	s, _, err := m.update(ctx, id, true)
	return s, err
}

// update also reports whether the fetch brought other servers than there were.
func (m *Manager) update(ctx context.Context, id string, notify bool) (_ *Subscription, changed bool, _ error) {
	cur, err := m.Get(id)
	if err != nil {
		return nil, false, err
	}
	if cur.Local() {
		return nil, false, errLocalSubscription
	}
	f, configs, ferr := m.download(ctx, cur.URL)
	if err := ctx.Err(); err != nil && ferr != nil {
		return nil, false, err // the caller gave up; that says nothing about the provider
	}

	m.mu.Lock()
	s, err := m.load(id) // re-read: it may have changed or gone while we fetched
	if err != nil {
		m.mu.Unlock()
		if ferr != nil && m.Diagnostic != nil {
			m.Diagnostic(ctx, "error", "Fetch before subscription reload failed", ferr)
		}
		return nil, false, err
	}
	if s.URL != cur.URL || s.revision != cur.revision {
		// A concurrent Alter/Update replaced the subscription while this fetch
		// ran. Never commit stale provider data over the newer definition.
		s = m.arranged(s)
		m.mu.Unlock()
		return s, false, nil
	}
	s.CheckedAt = m.now()
	if ferr != nil {
		s.LastError = ferr.Error()
		m.failed(id, s.CheckedAt)
	} else {
		had := s.Configs
		s.applyFetch(f, configs, s.CheckedAt)
		s.revision++
		delete(m.failures, id)
		changed = !sameServers(had, s.Configs)
	}
	err = m.save(s)
	if err == nil && ferr == nil {
		m.keepServerOrder(s)
	}
	view := m.arranged(s)
	m.mu.Unlock()
	if ferr != nil {
		if err != nil && m.Diagnostic != nil {
			m.Diagnostic(ctx, "error", "Save failed refresh", err)
		}
		return nil, false, ferr
	}
	if err != nil {
		return nil, false, fmt.Errorf("couldn't save the updated subscription: %w", err)
	}
	// The new servers are saved, so what runs must follow even if the caller has just left.
	m.configsChanged(context.WithoutCancel(ctx), s, notify)
	return view, changed, nil
}

// sameServers reports whether a and b hold the same servers, as far as what runs can depend
// on them: a rule or the selection finds one by its ID, or else the first with its name. So
// the order counts only among servers that share a name.
func sameServers(a, b []Config) bool {
	type server struct{ id, content string }
	byName := func(configs []Config) map[string][]server {
		named := make(map[string][]server, len(configs))
		for _, c := range configs {
			named[c.Name] = append(named[c.Name], server{c.ID, configContentID(c)})
		}
		return named
	}
	return maps.EqualFunc(byName(a), byName(b), slices.Equal[[]server])
}

// TestLatency probes the subscription's configs (all, or those of configIDs it has) and
// saves each result before reporting it. Probes cut short by ctx aren't saved. report is
// called from another goroutine, one result at a time, and never after TestLatency returns.
func (m *Manager) TestLatency(ctx context.Context, subID string, configIDs []string, probeURL string, currentTunName func() string, report func(configID string, l Latency)) error {
	s, err := m.Get(subID)
	if err != nil {
		return err
	}
	configs := s.Configs
	if len(configIDs) > 0 {
		byID := make(map[string]int, len(s.Configs))
		for i := range s.Configs {
			if _, exists := byID[s.Configs[i].ID]; !exists {
				byID[s.Configs[i].ID] = i
			}
		}
		configs = make([]Config, 0, len(configIDs))
		for _, id := range configIDs {
			// One can be gone since the caller read the list. The rest are still worth testing.
			if idx, ok := byID[id]; ok {
				configs = append(configs, s.Configs[idx])
			}
		}
		if len(configs) == 0 {
			return fmt.Errorf("config %q: %w", configIDs[0], ErrNotFound)
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	opt := xray.LatencyOptions{URL: probeURL, Timeout: latencyTimeout, CurrentTunName: currentTunName}
	if m.ProbeDNS != nil {
		opt.DNSServers = m.ProbeDNS()
	}
	expectedContent := make(map[string]string, len(configs))
	for _, c := range configs {
		expectedContent[c.ID] = configContentID(c)
	}
	// Each save writes and syncs the whole subscription, so the results that arrive during
	// one are saved together by the next. The channel has room for them all: a probe never
	// waits for the disk.
	finished := make(chan latencyResult, len(configs))
	saved := make(chan error, 1)
	go func() {
		var saveErr error
		for first := range finished {
			batch := []latencyResult{first}
			for len(finished) > 0 {
				batch = append(batch, <-finished)
			}
			if saveErr != nil {
				continue
			}
			if batch, saveErr = m.saveLatencies(subID, batch, expectedContent); saveErr != nil {
				cancel()
				continue
			}
			for _, r := range batch {
				report(r.configID, r.Latency)
			}
		}
		saved <- saveErr
	}()
	saveResult := func(id string, d time.Duration, err error) {
		l := Latency{Ms: d.Milliseconds(), TestedAt: m.now()}
		if err != nil {
			if ctx.Err() != nil {
				return // cancelled, not a verdict on the server
			}
			l = Latency{Error: err.Error(), TestedAt: l.TestedAt}
		}
		finished <- latencyResult{id, l}
	}
	var probes []xray.Probe
	for _, c := range configs {
		if ctx.Err() != nil {
			break
		}
		p := xray.Probe{Tag: c.ID, Outbound: c.Outbound, Servers: c.servers()}
		if c.Profile != nil {
			if m.BuildProbeProfile == nil {
				saveResult(c.ID, 0, errors.New("routing profile probe is unavailable"))
				continue
			}
			raw, err := m.BuildProbeProfile(c)
			if err != nil {
				saveResult(c.ID, 0, err)
				continue
			}
			if len(raw) == 0 {
				saveResult(c.ID, 0, errors.New("routing profile probe is empty"))
				continue
			}
			p.Profile = raw
		}
		probes = append(probes, p)
	}
	xray.MeasureEach(ctx, probes, opt, latencyWorkers, saveResult)
	close(finished)
	return <-saved
}

type latencyResult struct {
	configID string
	Latency
}

// saveLatencies saves results in one write and returns those it kept: not the ones whose
// config the provider dropped or changed while its probe ran, or that are out of date.
// contentIDs holds what each config was when it was probed.
func (m *Manager) saveLatencies(subID string, results []latencyResult, contentIDs map[string]string) ([]latencyResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cs, err := m.loadCached(subID)
	if err != nil {
		return nil, err
	}
	cur := cloneSub(cs.sub)
	var kept []latencyResult
	for _, r := range results {
		idx, ok := cs.byID[r.configID]
		if !ok || configContentID(cur.Configs[idx]) != contentIDs[r.configID] {
			continue
		}
		cfg := &cur.Configs[idx]
		if cfg.Latency != nil && cfg.Latency.TestedAt.After(r.TestedAt) {
			continue
		}
		l := r.Latency
		cfg.Latency = &l
		kept = append(kept, r)
	}
	if len(kept) == 0 {
		return nil, nil
	}
	if err := m.save(cur); err != nil {
		return nil, fmt.Errorf("save latency: %w", err)
	}
	return kept, nil
}

func sameActive(a, b Active) bool {
	return a.SubscriptionID == b.SubscriptionID && a.ConfigID == b.ConfigID &&
		a.Name == b.Name && activeContentID(a) == activeContentID(b)
}

// Active returns the selected config. The subscription's current config with the
// same ID wins over the saved copy, and repairs the copy when possible; the copy is
// only the fallback while the config is missing or its subscription is removed.
func (m *Manager) Active() (Active, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, err := m.readActive()
	if err != nil {
		return Active{}, err
	}
	if a.SubscriptionID == "" || a.ConfigID == "" {
		return a, nil
	}
	cs, err := m.loadCached(a.SubscriptionID)
	if err != nil {
		return a, nil
	}
	idx, ok := cs.byID[a.ConfigID]
	if !ok {
		return a, nil
	}
	fresh := cs.sub.Configs[idx].Active(a.SubscriptionID)
	if sameActive(a, fresh) {
		return a, nil
	}
	if err := m.writeActive(fresh); err != nil {
		m.log("error", "save selection: "+err.Error())
	}
	return fresh, nil
}

func (m *Manager) SetActive(a Active) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.writeActive(a)
}

// ReplaceDamagedActive saves a over a selection file that can't be read, and keeps that
// file as active.json.bad. If it can't save, the damaged file goes back: without a
// selection, traffic for the proxy would go out directly.
func (m *Manager) ReplaceDamagedActive(a Active) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	bad := m.activePath + ".bad"
	if err := userfs.Rename(m.activePath, bad); err != nil {
		return fmt.Errorf("move the damaged selection aside: %w", err)
	}
	if err := m.writeActive(a); err != nil {
		return errors.Join(err, userfs.Rename(bad, m.activePath))
	}
	return nil
}

// Run refreshes due subscriptions until ctx is done.
// SetInterval sets how often subscriptions without their own interval refresh.
func (m *Manager) SetInterval(d time.Duration) {
	if d > 0 {
		m.interval.Store(int64(d))
	}
}

// Interval is how often s refreshes in the background.
func (m *Manager) Interval(s *Subscription) time.Duration { return s.interval(m.defaultInterval()) }

func (m *Manager) defaultInterval() time.Duration {
	if d := time.Duration(m.interval.Load()); d > 0 {
		return d
	}
	return DefaultInterval
}

func (m *Manager) Run(ctx context.Context) {
	defer m.guard(ctx)
	for {
		m.refreshDue(ctx)
		select {
		case <-m.wake: // its own failures are in the plan that follows
		default:
		}
		t := time.NewTimer(m.nextCheck())
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-m.wake: // a refresh the person asked for failed: its retry may come first
			t.Stop()
		}
	}
}

// failed plans the next try of a subscription whose refresh failed at now. Expects m.mu held.
func (m *Manager) failed(id string, now time.Time) {
	f := m.failures[id]
	delay := retryDelays[min(f.count, len(retryDelays)-1)]
	f.count++
	// Spread them out: everything that failed with the network would come back at once.
	f.retryAt = now.Add(delay + mrand.N(delay/10))
	m.failures[id] = f
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// nextCheck is how long Run sleeps: until the next retry, if that comes before the regular
// check. A retry that is already past has had its turn, and waits for the regular check.
func (m *Manager) nextCheck() time.Duration {
	all, _ := m.List()
	m.mu.RLock()
	defer m.mu.RUnlock()
	wait, now := checkEvery, m.now()
	sooner := func(at time.Time) {
		if d := at.Sub(now); d > 0 {
			wait = min(wait, d)
		}
	}
	for _, f := range m.failures {
		sooner(f.retryAt)
	}
	// A failure saved before this process started is retried as due says, with no count here.
	for i := range all {
		s := &all[i]
		if _, counted := m.failures[s.ID]; !counted && !s.Local() && s.LastError != "" {
			sooner(cmp.Or(s.CheckedAt, s.CreatedAt).Add(retryDelays[0]))
		}
	}
	return wait
}

func (m *Manager) refreshDue(ctx context.Context) {
	all, err := m.List()
	if err != nil {
		m.log("error", "list subscriptions: "+err.Error())
		return
	}
	def := m.defaultInterval()
	var wg sync.WaitGroup
	var refreshed atomic.Int32
	var changed atomic.Bool
	for _, s := range all {
		m.mu.RLock()
		retryAt := m.failures[s.ID].retryAt
		m.mu.RUnlock()
		if !s.due(m.now(), def, retryAt) {
			continue
		}
		wg.Add(1)
		go func(s Subscription) {
			defer wg.Done()
			defer m.guard(ctx)
			u, other, err := m.update(ctx, s.ID, false)
			if err != nil {
				if m.Diagnostic != nil {
					m.Diagnostic(ctx, "warn", "Scheduled subscription refresh "+s.ID, err)
				} else {
					m.log("warn", fmt.Sprintf("subscription %s: %v", s.Name, err))
				}
			} else {
				refreshed.Add(1)
				if other {
					changed.Store(true)
				}
				m.log("info", fmt.Sprintf("subscription %s refreshed (%d configs)", u.Name, len(u.Configs)))
			}
		}(s)
	}
	wg.Wait()
	if refreshed.Load() > 0 {
		if changed.Load() || m.OnRefresh == nil {
			m.changed(ctx)
		} else {
			m.OnRefresh(ctx)
		}
		debug.FreeOSMemory()
	}
}

// endpointShape is the part of an outbound that names the remote endpoint.
// Credentials, UUIDs and other rotatable settings are deliberately excluded.
type streamShape struct {
	Network     string
	Security    string
	TLSSettings struct {
		ServerName string
	}
	WSSettings struct {
		Path    string
		Host    string
		Headers struct {
			Host string
		}
	}
}

type endpointShape struct {
	Protocol       string
	Settings       json.RawMessage
	StreamSettings streamShape
}

// servers lists the addresses the config connects to.
func (c Config) servers() []string {
	outbounds := []json.RawMessage{c.Outbound}
	if c.Profile != nil {
		outbounds = c.Profile.Outbounds
	}
	var out []string
	for _, raw := range outbounds {
		var o struct{ Settings json.RawMessage }
		if json.Unmarshal(raw, &o) != nil {
			continue
		}
		if address, _ := serverAddress(o.Settings); address != "" {
			out = append(out, strings.ToLower(address))
		}
	}
	return out
}

type endpointKey struct {
	Protocol string
	Address  string
	Port     int
	Stream   streamShape
}

func normalizedEndpoint(raw json.RawMessage) (endpointShape, bool) {
	var e endpointShape
	if err := json.Unmarshal(raw, &e); err != nil {
		return endpointShape{}, false
	}
	e.StreamSettings.Security = strings.ToLower(e.StreamSettings.Security)
	switch e.StreamSettings.Network {
	case "", "raw", "tcp":
		e.StreamSettings.Network = "tcp"
	case "ws", "websocket":
		e.StreamSettings.Network = "ws"
	}
	serverName := e.StreamSettings.TLSSettings.ServerName
	e.StreamSettings.TLSSettings.ServerName = ""
	if e.StreamSettings.Network != "ws" {
		return e, true
	}
	ws := &e.StreamSettings.WSSettings
	if ws.Host == "" {
		ws.Host = ws.Headers.Host
	}
	if ws.Host == "" && e.StreamSettings.Security == "tls" {
		ws.Host = serverName
	}
	if ws.Host == "" {
		ws.Host, _ = serverAddress(e.Settings)
	}
	if !strings.HasPrefix(ws.Path, "/") {
		ws.Path = "/" + ws.Path
	}
	ws.Headers.Host = ""
	return e, true
}

func configEndpointKey(c Config) (endpointKey, bool) {
	shape, ok := normalizedEndpoint(c.Outbound)
	if !ok {
		return endpointKey{}, false
	}
	address, port := c.Address, c.Port
	if address == "" || port == 0 {
		sa, sp := serverAddress(shape.Settings)
		if address == "" {
			address = sa
		}
		if port == 0 {
			port = sp
		}
	}
	return endpointKey{Protocol: shape.Protocol, Address: address, Port: port, Stream: shape.StreamSettings}, true
}

func activeContentID(a Active) string {
	return configContentID(Config{Outbound: a.Outbound, Profile: a.Profile})
}

// reconcileConfigIDs keeps the previous stable ID for a provider entry whose
// settings rotated. Exact content, unique names, unique normalized endpoints,
// and finally each duplicate name's order cover ordinary subscription updates
// without tying identity to credentials or the contents of balanced profiles.
func reconcileConfigIDs(old, next []Config) []Config {
	if len(old) == 0 || len(next) == 0 {
		return next
	}
	usedOld := make([]bool, len(old))
	owner := make([]int, len(next))
	for i := range owner {
		owner[i] = -1
	}
	assign := func(oi, ni int) {
		owner[ni] = oi
		usedOld[oi] = true
	}

	// 1. Unchanged content keeps its identity, even when the provider swapped
	// remarks between entries or renamed them.
	oldByContent := make(map[string][]int)
	for j := range old {
		id := configContentID(old[j])
		oldByContent[id] = append(oldByContent[id], j)
	}
	nextByContent := make(map[string][]int)
	for i := range next {
		id := configContentID(next[i])
		nextByContent[id] = append(nextByContent[id], i)
	}
	for id, oi := range oldByContent {
		ni := nextByContent[id]
		if len(oi) == 1 && len(ni) == 1 && !usedOld[oi[0]] && owner[ni[0]] < 0 {
			assign(oi[0], ni[0])
		}
	}

	// 2. A display name present once on each side follows a rotated entry.
	oldByName := make(map[string][]int)
	for j := range old {
		if usedOld[j] {
			continue
		}
		if name := old[j].Name; name != "" {
			oldByName[name] = append(oldByName[name], j)
		}
	}
	nextByName := make(map[string][]int)
	for i := range next {
		if owner[i] >= 0 {
			continue
		}
		if name := next[i].Name; name != "" {
			nextByName[name] = append(nextByName[name], i)
		}
	}
	for name, oi := range oldByName {
		ni := nextByName[name]
		if len(oi) == 1 && len(ni) == 1 && !usedOld[oi[0]] && owner[ni[0]] < 0 {
			assign(oi[0], ni[0])
		}
	}

	// 3. A unique endpoint follows an entry whose name was also edited.
	oldByEndpoint := make(map[endpointKey][]int)
	for j := range old {
		if usedOld[j] {
			continue
		}
		if k, ok := configEndpointKey(old[j]); ok {
			oldByEndpoint[k] = append(oldByEndpoint[k], j)
		}
	}
	nextByEndpoint := make(map[endpointKey][]int)
	for i := range next {
		if owner[i] >= 0 {
			continue
		}
		if k, ok := configEndpointKey(next[i]); ok {
			nextByEndpoint[k] = append(nextByEndpoint[k], i)
		}
	}
	for k, oi := range oldByEndpoint {
		ni := nextByEndpoint[k]
		if len(oi) == 1 && len(ni) == 1 && !usedOld[oi[0]] && owner[ni[0]] < 0 {
			assign(oi[0], ni[0])
		}
	}

	// 4. Remaining same-name entries keep their occurrence order, so a provider
	// changing every member of duplicate-name profiles preserves each slot.
	oldRemaining := make(map[string][]int)
	for j := range old {
		if !usedOld[j] && old[j].Name != "" {
			oldRemaining[old[j].Name] = append(oldRemaining[old[j].Name], j)
		}
	}
	nextRemaining := make(map[string][]int)
	for i := range next {
		if owner[i] < 0 && next[i].Name != "" {
			nextRemaining[next[i].Name] = append(nextRemaining[next[i].Name], i)
		}
	}
	for name, oi := range oldRemaining {
		ni := nextRemaining[name]
		// With a different count, occurrence order cannot tell which entry
		// survived; assigning an old ID would move its references to a stranger.
		if len(oi) != len(ni) {
			continue
		}
		for k := range oi {
			assign(oi[k], ni[k])
		}
	}

	out := slices.Clone(next)
	// Reserve every previous ID, including removed entries, so a fresh config
	// whose content hash happens to equal an old ID cannot inherit saved references.
	usedIDs := make(map[string]bool, len(old)+len(out))
	for j := range old {
		if old[j].ID != "" {
			usedIDs[old[j].ID] = true
		}
	}
	for i, oi := range owner {
		if oi >= 0 {
			out[i].ID = old[oi].ID
		}
	}
	for i, oi := range owner {
		if oi >= 0 {
			continue
		}
		id := out[i].ID
		if id == "" {
			id = configContentID(out[i])
		}
		if usedIDs[id] {
			base := id
			for salt := 1; ; salt++ {
				raw, _ := json.Marshal(struct {
					Base string
					Salt int
				}{base, salt})
				id = configID(raw)
				if !usedIDs[id] {
					break
				}
			}
		}
		out[i].ID = id
		usedIDs[id] = true
	}
	return out
}

// activeReplacement follows rotated settings without confusing servers that share a
// display name. Ambiguous replacements keep the saved copy running.
func activeReplacement(a Active, configs []Config) (Config, bool) {
	old, ok := normalizedEndpoint(a.Outbound)
	if !ok {
		return Config{}, false
	}
	address, port := serverAddress(old.Settings)
	var named, matched []Config
	for _, c := range configs {
		if c.Name != a.Name {
			continue
		}
		named = append(named, c)
		next, ok := normalizedEndpoint(c.Outbound)
		if !ok {
			continue
		}
		if address != "" && c.Address == address && c.Port == port && next.Protocol == old.Protocol && next.StreamSettings == old.StreamSettings {
			matched = append(matched, c)
		}
	}
	if len(matched) == 1 {
		return matched[0], true
	}
	if len(named) == 1 {
		return named[0], true
	}
	return Config{}, false
}

// configsChanged runs after s got new configs. If the selection's ID is gone but a
// unambiguous replacement remains, the selection moves to it; otherwise the
// copy keeps running. Then OnChange lets pinned rules re-resolve; past applyWait that goes on
// without the caller.
func (m *Manager) configsChanged(ctx context.Context, s *Subscription, notify bool) {
	m.mu.Lock()
	cur, loadErr := m.load(s.ID)
	if loadErr != nil || cur.revision != s.revision {
		// A newer refresh or removal owns active-copy reconciliation now.
		m.mu.Unlock()
		if notify {
			m.changedSoon(ctx)
		}
		return
	}
	s = cur
	a, err := m.readActive()
	if err == nil && a.SubscriptionID == s.ID && a.ConfigID != "" {
		if c, ok := s.config(a.ConfigID); ok {
			if !sameActive(a, c.Active(s.ID)) {
				if err := m.writeActive(c.Active(s.ID)); err != nil {
					m.log("error", "save selection: "+err.Error())
				} else {
					m.log("info", fmt.Sprintf("active config %q updated from subscription", c.Name))
				}
			}
		} else {
			moved := false
			if c, ok := activeReplacement(a, s.Configs); ok {
				err = m.writeActive(c.Active(s.ID))
				moved = err == nil
			}
			switch {
			case moved:
				m.log("info", fmt.Sprintf("active config %q changed upstream; switched to its new settings", a.Name))
			case err != nil:
				m.log("error", "save selection: "+err.Error())
			default:
				m.log("warn", fmt.Sprintf("active config %q is no longer in %s; it keeps running", a.Name, s.Name))
			}
		}
	}
	m.mu.Unlock()
	if notify {
		m.changedSoon(ctx)
	}
}

// guard hands a panic of a goroutine that nobody waits for to OnPanic. Defer it directly.
func (m *Manager) guard(ctx context.Context) {
	if r := recover(); r != nil {
		m.panicked(ctx, "subscription refresh", r)
	}
}

func (m *Manager) panicked(ctx context.Context, where string, value any) {
	if m.OnPanic == nil {
		panic(value)
	}
	m.OnPanic(ctx, where, value)
}

// changedSoon is changed for a caller that answers after applyWait at the latest. A panic
// until then is the caller's, and OnPanic's after it.
func (m *Manager) changedSoon(ctx context.Context) {
	if m.OnChange == nil {
		return
	}
	done, answered, panicked := make(chan struct{}), make(chan struct{}), make(chan string)
	defer close(answered)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				select {
				case panicked <- fmt.Sprintf("%v\n%s", r, debug.Stack()):
				case <-answered:
					m.panicked(ctx, "subscription apply", r)
				}
			}
		}()
		m.OnChange(ctx)
		close(done)
	}()
	t := time.NewTimer(applyWait)
	defer t.Stop()
	select {
	case <-done:
	case said := <-panicked:
		panic(said)
	case <-t.C:
	}
}

func (m *Manager) changed(ctx context.Context) {
	if m.OnChange != nil {
		m.OnChange(ctx)
	}
}

// attempt is what one way to the provider brought.
type attempt struct {
	fetched
	configs  []Config
	err      error
	arrived  bool // or it is the zero attempt, of one that is still under way
	panicked any
}

// download fetches and parses u within fetchTimeout. It asks directly, and through the proxy
// as well once that failed (censored provider domains, or an ISP serving a block page, which
// doesn't parse) or took directTimeout. The first list of servers wins. Each way is tried
// once: nothing that can still answer is given up before the limit.
func (m *Manager) download(ctx context.Context, u string) (fetched, []Config, error) {
	limited, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel() // and with it the attempt that lost
	try := func(client *http.Client) <-chan attempt {
		got := make(chan attempt, 1)
		go func() {
			var a attempt
			defer func() {
				if r := recover(); r != nil { // the caller's goroutine is the one that is guarded
					a.panicked = fmt.Sprintf("%v\n%s", r, debug.Stack())
				}
				got <- a
			}()
			a.fetched, a.configs, a.err = fetchAndParse(limited, client, u)
			a.arrived = true
		}()
		return got
	}

	direct, slow := try(m.direct), (<-chan time.Time)(nil)
	if m.viaProxy != nil {
		t := time.NewTimer(directTimeout)
		defer t.Stop()
		slow = t.C
	}
	var proxied <-chan attempt
	var directErr, proxyErr error
	for {
		var got attempt
		select {
		case <-limited.Done():
		case <-slow:
		case got = <-direct:
			direct, directErr = nil, got.err
		case got = <-proxied:
			proxied, proxyErr = nil, got.err
		}
		if got.panicked != nil {
			panic(got.panicked)
		}
		// Parsing can't be interrupted, so a result may have outlived the limit.
		if limited.Err() != nil {
			if err := ctx.Err(); err != nil {
				return fetched{}, nil, err // the caller gave up; that says nothing about the provider
			}
			return fetched{}, nil, m.outOfTime(ctx, directErr, proxyErr)
		}
		if got.arrived && got.err == nil {
			if proxyWon := direct != nil || directErr != nil; proxyWon && m.Diagnostic != nil {
				cancel()
				m.Diagnostic(ctx, "warn", "Direct subscription fetch failed, recovered via proxy",
					cmp.Or(directErr, fmt.Errorf("no answer in %s", directTimeout)))
			}
			return got.fetched, got.configs, nil
		}
		switch {
		case slow != nil: // the direct attempt failed, or is no longer alone
			slow, proxied = nil, try(m.viaProxy)
		case direct != nil || proxied != nil: // the other one can still answer
		case proxyErr == nil || errors.Is(proxyErr, xray.ErrNotRunning):
			return fetched{}, nil, wrapFetch(directErr)
		default:
			return fetched{}, nil, wrapFetch(fmt.Errorf("%v; via proxy: %v", directErr, proxyErr))
		}
	}
}

// outOfTime is the error of a fetch that reached its limit. A provider that did answer one
// way, if only with a refusal, isn't called silent: what it said is of more use.
func (m *Manager) outOfTime(ctx context.Context, directErr, proxyErr error) error {
	said := func(err error) string {
		if err == nil {
			return "no answer in time"
		}
		return err.Error()
	}
	all := fmt.Errorf("%s; via proxy: %s", said(directErr), said(proxyErr))
	if answer := (*answerError)(nil); errors.As(directErr, &answer) || errors.As(proxyErr, &answer) {
		return wrapFetch(all)
	}
	if (directErr != nil || proxyErr != nil) && m.Diagnostic != nil {
		m.Diagnostic(ctx, "warn", "Subscription fetch reached its limit", all)
	}
	return ErrSilent
}

// answerError is a fetch that failed although the provider, or something in its place,
// answered.
type answerError struct{ error }

func (e *answerError) Unwrap() error { return e.error }

func fetchAndParse(ctx context.Context, client *http.Client, u string) (fetched, []Config, error) {
	f, err := fetch(ctx, client, u)
	if err != nil {
		return fetched{}, nil, err
	}
	configs, skipped, err := parse(f.body)
	if err != nil {
		return fetched{}, nil, &answerError{err}
	}
	f.skipped = skipped
	return f, configs, nil
}

func wrapFetch(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrFetch, err)
}

// applyFetch replaces the configs, preserving stable IDs and keeping latency results
// only for configs whose settings did not change.
func (s *Subscription) applyFetch(f fetched, configs []Config, now time.Time) {
	configs = reconcileConfigIDs(s.Configs, configs)
	if len(s.Configs) > 0 {
		latencies := make(map[string]*Latency, len(s.Configs))
		for i := range s.Configs {
			if s.Configs[i].Latency != nil {
				id := configContentID(s.Configs[i])
				if _, exists := latencies[id]; !exists {
					latencies[id] = s.Configs[i].Latency
				}
			}
		}
		if len(latencies) > 0 {
			for i := range configs {
				if lat, ok := latencies[configContentID(configs[i])]; ok {
					configs[i].Latency = lat
				}
			}
		}
	}
	s.Configs = configs
	s.Skipped, s.SkippedCount = f.skipped.entries, f.skipped.count
	s.Usage = f.usage
	s.ProviderIntervalMinutes = uint32(f.interval / time.Minute)
	s.UpdatedAt = now
	s.LastError = ""
}

func (m *Manager) checkUniqueURL(u, exceptID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.checkUniqueURLLocked(u, exceptID)
}

func (m *Manager) checkUniqueURLLocked(u, exceptID string) error {
	all, _, err := m.listLocked(savedOrder{}) // the order makes no difference
	if err != nil {
		return err
	}
	for _, s := range all {
		if s.URL == u && s.ID != exceptID {
			return fmt.Errorf("subscription %q has this url: %w", s.Name, ErrExists)
		}
	}
	return nil
}

func (m *Manager) getCachedRead(id string) (*cachedSub, bool) {
	fi, err := os.Stat(m.path(id))
	if err != nil {
		return nil, false
	}
	m.mu.RLock()
	cs := m.subCache[id]
	m.mu.RUnlock()
	if cs != nil && sameFileStat(cs.fi, fi) {
		return cs, true
	}
	return nil, false
}

// loadCached expects m.mu to be held.
func (m *Manager) loadCached(id string) (*cachedSub, error) {
	if !validID(id) {
		return nil, fmt.Errorf("subscription %q: %w", id, ErrNotFound)
	}
	p := m.path(id)
	fi, statErr := os.Stat(p)
	if statErr == nil {
		if cs := m.subCache[id]; cs != nil && sameFileStat(cs.fi, fi) {
			return cs, nil
		}
	} else if errors.Is(statErr, fs.ErrNotExist) {
		delete(m.subCache, id)
		return nil, fmt.Errorf("subscription %q: %w", id, ErrNotFound)
	}
	raw, err := userfs.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		delete(m.subCache, id)
		return nil, fmt.Errorf("subscription %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, err
	}
	var s Subscription
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("subscription %s: %w", id, err)
	}
	s.Name = CleanText(s.Name) // saved by a masir that kept names as they came
	for i := range s.Configs {
		c := &s.Configs[i]
		c.Name = CleanText(c.Name)
		if len(c.SourceJSON) == 0 && c.SourceRef != "" {
			c.SourceJSON = s.Sources[c.SourceRef]
		}
		c.Profile.initSummary()
	}
	if fi2, err := os.Stat(p); err == nil {
		fi = fi2
	}
	cs := newCachedSub(fi, &s)
	if fi != nil {
		m.subCache[id] = cs
	}
	return cs, nil
}

// load expects m.mu to be held. Returns a mutable clone safe to edit and pass to save.
func (m *Manager) load(id string) (*Subscription, error) {
	cs, err := m.loadCached(id)
	if err != nil {
		return nil, err
	}
	return cloneSub(cs.sub), nil
}

// save expects m.mu to be held.
func (m *Manager) save(s *Subscription) error {
	persisted, raw, err := encode(s)
	if err != nil {
		return err
	}
	p := m.path(s.ID)
	_, statErr := os.Stat(p)
	if err := userfs.Write(p, raw); err != nil {
		delete(m.subCache, s.ID)
		return err
	}
	m.saved(s, persisted)
	if errors.Is(statErr, fs.ErrNotExist) {
		m.keepOrder() // a new one
	}
	return nil
}

// encode is s as its file holds it.
func encode(s *Subscription) (persisted Subscription, raw []byte, err error) {
	// Project into references without mutating the caller or duplicating shared bytes.
	persisted = *s
	persisted.Configs = slices.Clone(s.Configs)
	persisted.Sources = make(map[string]json.RawMessage)
	for i := range persisted.Configs {
		c := &persisted.Configs[i]
		if len(c.SourceJSON) == 0 {
			continue
		}
		if c.SourceRef == "" {
			c.SourceRef = sourceID(c.SourceJSON)
		}
		persisted.Sources[c.SourceRef] = c.SourceJSON
		c.SourceJSON = nil
	}
	raw, err = json.MarshalIndent(&persisted, "", "  ")
	return persisted, raw, err
}

// saved caches s, whose file was just written as persisted. Expects m.mu to be held.
func (m *Manager) saved(s *Subscription, persisted Subscription) {
	fi, err := os.Stat(m.path(s.ID))
	if err != nil {
		delete(m.subCache, s.ID)
		return
	}
	cached := *s
	cached.Sources = persisted.Sources
	cached.Configs = slices.Clone(s.Configs)
	for i := range cached.Configs {
		c := &cached.Configs[i]
		if c.SourceRef == "" {
			c.SourceRef = persisted.Configs[i].SourceRef
		}
		if c.SourceRef != "" {
			if src, ok := cached.Sources[c.SourceRef]; ok {
				c.SourceJSON = src
			}
		}
	}
	m.subCache[s.ID] = newCachedSub(fi, &cached)
}

func (m *Manager) readActive() (Active, error) {
	fi, statErr := os.Stat(m.activePath)
	if statErr == nil && m.activeKnown && sameFileStat(m.activeFI, fi) {
		return m.activeCache, nil
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		m.activeFI, m.activeCache, m.activeKnown = nil, Active{}, true
		return Active{}, nil
	}
	raw, err := userfs.ReadFile(m.activePath)
	if errors.Is(err, fs.ErrNotExist) {
		m.activeFI, m.activeCache, m.activeKnown = nil, Active{}, true
		return Active{}, nil
	}
	if err != nil {
		return Active{}, err
	}
	var a Active
	if err := json.Unmarshal(raw, &a); err != nil {
		return Active{}, err
	}
	a.Name = CleanText(a.Name)
	if fi2, err := os.Stat(m.activePath); err == nil {
		m.activeFI, m.activeCache, m.activeKnown = fi2, a, true
	} else {
		m.activeKnown = false
	}
	return a, nil
}

func (m *Manager) writeActive(a Active) error {
	raw, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	if err := userfs.Write(m.activePath, raw); err != nil {
		m.activeKnown = false
		return err
	}
	if fi, err := os.Stat(m.activePath); err == nil {
		m.activeFI, m.activeCache, m.activeKnown = fi, a, true
	} else {
		m.activeKnown = false
	}
	return nil
}

func (m *Manager) path(id string) string { return filepath.Join(m.dir, id+".json") }

func (m *Manager) log(level, msg string) {
	if m.Log != nil {
		m.Log(level, msg)
	}
}

// validID also keeps request IDs from escaping the subscriptions directory.
func validID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for i := 0; i < 16; i++ {
		c := id[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func checkURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("url must be an http(s) address: %w", ErrInvalid)
	}
	return u.String(), nil
}

func hostOf(u string) string {
	p, _ := url.Parse(u)
	return p.Hostname()
}
