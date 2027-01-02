package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

type subNodes struct {
	sub     *pb.Subscription
	configs []*pb.SubscriptionConfig
}

// node identifies one config: "<subscription id>/<config id>", the picker's value.
func nodeKey(subID, cfgID string) string { return subID + "/" + cfgID }

func splitKey(k string) (subID, cfgID string) {
	subID, cfgID, _ = strings.Cut(k, "/")
	return
}

// loadNodes returns every subscription with its configs, in the order the daemon keeps.
func loadNodes() ([]subNodes, error) {
	return fetchSubNodes(true)
}

// loadSubs returns subscription metadata without config payloads, in the same order.
func loadSubs() ([]subNodes, error) {
	return fetchSubNodes(false)
}

func fetchSubNodes(includeConfigs bool) ([]subNodes, error) {
	c, err := daemon()
	if err != nil {
		return nil, err
	}
	ctx, cancel := rpc()
	defer cancel()
	list, err := c.ListSubscriptions(ctx, &pb.ListSubscriptionsRequest{IncludeConfigs: includeConfigs})
	if err != nil {
		return nil, err
	}
	out := make([]subNodes, len(list.Subscriptions))
	for i, s := range list.Subscriptions {
		out[i] = subNodes{sub: s, configs: s.Configs}
	}
	return out, nil
}

// findNode looks a config up by id across subscriptions, or by "<sub>/<cfg>".
func findNode(all []subNodes, id string) (subNodes, *pb.SubscriptionConfig, bool) {
	wantSub, wantCfg := "", id
	if strings.Contains(id, "/") {
		wantSub, wantCfg = splitKey(id)
	}
	for _, s := range all {
		if wantSub != "" && s.sub.Id != wantSub {
			continue
		}
		for _, c := range s.configs {
			if c.Id == wantCfg {
				return s, c, true
			}
		}
	}
	return subNodes{}, nil, false
}

func latencyText(l *pb.LatencyResult) string {
	if l == nil {
		return ""
	}
	if l.Error != "" {
		if strings.Contains(l.Error, "deadline") || strings.Contains(l.Error, "timeout") {
			return ui.Red("timeout")
		}
		return ui.Red("error")
	}
	ms := fmt.Sprintf("%dms", l.LatencyMs)
	switch {
	case l.LatencyMs < 300:
		return ui.Green(ms)
	case l.LatencyMs < 800:
		return ui.Yellow(ms)
	default:
		return ui.Red(ms)
	}
}

// subHint is a subscription's header line: config count, traffic, expiry.
func subHint(s *pb.Subscription) string {
	parts := []string{fmt.Sprintf("%d config%s", s.ConfigCount, plural(int(s.ConfigCount)))}
	if u := s.Usage; u != nil {
		used := u.UploadBytes + u.DownloadBytes
		if u.TotalBytes > 0 {
			parts = append(parts, formatBytes(used)+" / "+formatBytes(u.TotalBytes))
		} else if used > 0 {
			parts = append(parts, formatBytes(used)+" used")
		}
	}
	hint := ui.Dim(strings.Join(parts, " · "))
	if u := s.Usage; u != nil && u.ExpireAtMs > 0 {
		exp := time.UnixMilli(u.ExpireAtMs)
		if time.Now().After(exp) {
			hint += ui.Dim(" · ") + ui.Red("expired "+exp.Format("2006-01-02"))
		} else {
			hint += ui.Dim(" · expires " + exp.Format("2006-01-02"))
		}
	}
	return hint
}

// pickNode shows every subscription's configs grouped. Once scrolling pauses, configs on
// screen are latency tested fresh, each on its own, and a test is cancelled when its row scrolls away.
// l retests the item under the cursor, a retests everything. It returns the chosen
// "<sub>/<cfg>" key and whether its fresh probe succeeded.
func pickNode(all []subNodes, msg, activeKey string) (string, bool, error) {
	c, err := daemon()
	if err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithCancel(appCtx)
	pr := &prober{c: c, ctx: ctx, inflight: map[string]inflight{}, results: map[string]string{},
		responded: map[string]bool{}, visible: map[string]bool{}, sem: make(chan struct{}, probeWorkers)}
	defer func() { cancel(); pr.stop(); pr.wg.Wait() }()

	groups := make([]ui.PickGroup, 0, len(all))
	for _, s := range all {
		g := ui.PickGroup{Label: s.sub.Name, Hint: subHint(s.sub)}
		if len(all) == 1 {
			g.Label = "" // one subscription: a flat list, no group header
		}
		for _, cfg := range s.configs {
			key := nodeKey(s.sub.Id, cfg.Id)
			hint := ui.Dim(cfg.Protocol)
			if key == activeKey {
				hint += " " + ui.Green("(active)")
			}
			pr.results[key] = latencyText(cfg.Latency) // shown until its fresh test starts
			g.Items = append(g.Items, ui.PickItem{
				Value:  key,
				Label:  cfg.Name,
				Hint:   hint,
				Search: cfg.Protocol + " " + s.sub.Name + " " + cfg.Address,
				Opaque: true,
				Suffix: pr.results[key],
			})
		}
		groups = append(groups, g)
	}

	pr.picker = ui.NewPicker(ui.PickParams{
		Context:   ctx,
		Message:   msg,
		Groups:    groups,
		Initial:   []string{activeKey},
		OnVisible: pr.onVisible,
		Keys: []ui.PickKey{
			{Key: 'l', Help: "l retest", Run: pr.retest},
			{Key: 'a', Help: "a retest all", Run: func(string) { pr.retestAll() }},
		},
	})
	vals, err := pr.picker.Run()
	if err != nil {
		return "", false, err
	}
	pr.mu.Lock()
	responded := pr.responded[vals[0]]
	pr.mu.Unlock()
	return vals[0], responded, nil
}

// probeWorkers bounds how many configs are tested at once; each test runs a
// temporary Xray in the daemon.
const probeWorkers = 8

type inflight struct {
	cancel context.CancelFunc
	gen    uint64 // tells a finishing test whether it's still the current one
}

// prober runs the picker's latency tests. onVisible and the key handlers run on the
// picker's loop; tests finish on their own goroutines, so state sits behind mu.
type prober struct {
	c      pb.DaemonServiceClient
	ctx    context.Context
	picker *ui.Picker
	sem    chan struct{}
	wg     sync.WaitGroup

	run       probeRun // the rows' tests, which queue for the same workers
	mu        sync.Mutex
	inflight  map[string]inflight
	results   map[string]string // last result shown per row
	responded map[string]bool   // present once tested this run, true on success
	visible   map[string]bool
	nextGen   uint64
	rows      []string    // visible, top to bottom
	settle    *time.Timer // starts the tests once scrolling pauses
}

// scrollPause is how long the list must hold still before the rows on it are tested.
// Scrolling past a hundred servers shouldn't connect to each of them.
const scrollPause = 300 * time.Millisecond

func (p *prober) onVisible(values []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.visible == nil {
		p.visible = make(map[string]bool, len(values))
	} else {
		clear(p.visible)
	}
	for _, v := range values {
		p.visible[v] = true
	}
	for v := range p.inflight {
		if !p.visible[v] {
			p.stopLocked(v)
		}
	}
	p.rows = slices.Clone(values)
	if p.settle == nil { // the list just opened
		p.settle = time.AfterFunc(0, p.testVisible)
	} else {
		p.settle.Reset(scrollPause)
	}
}

func (p *prober) testVisible() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil {
		return
	}
	for _, v := range p.rows {
		if _, tested := p.responded[v]; !tested {
			p.startLocked(v)
		}
	}
}

// stop keeps a pending pause from starting tests. Call it once ctx is cancelled.
func (p *prober) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.settle != nil {
		p.settle.Stop()
	}
}

func (p *prober) retest(v string) {
	if v == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopLocked(v)
	delete(p.responded, v)
	p.startLocked(v)
}

func (p *prober) retestAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for v := range p.inflight {
		p.stopLocked(v)
	}
	clear(p.responded) // rows off screen get tested when they scroll in
	for v := range p.visible {
		p.startLocked(v)
	}
}

// startLocked expects p.mu held.
func (p *prober) startLocked(v string) {
	if _, running := p.inflight[v]; running {
		return
	}
	ctx, cancel := context.WithCancel(p.ctx)
	p.nextGen++
	gen := p.nextGen
	p.inflight[v] = inflight{cancel: cancel, gen: gen}
	p.picker.SetSuffix(v, "", true)
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer cancel()
		select {
		case p.sem <- struct{}{}:
			defer func() { <-p.sem }()
		case <-ctx.Done():
			return
		}
		sub, cfg := splitKey(v)
		var text string
		var responded bool
		err := probe(ctx, p.c, &p.run, sub, []string{cfg}, func(_ string, l *pb.LatencyResult) {
			text = latencyText(l)
			responded = l != nil && l.Error == ""
		})
		if ctx.Err() != nil {
			return // scrolled away, retested, or the app is quitting
		}
		switch {
		case text != "":
		case errors.Is(err, errTestStopped):
			text = ui.Red("no answer")
		case err != nil:
			text = ui.Red("error")
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if cur, ok := p.inflight[v]; !ok || cur.gen != gen {
			return
		}
		delete(p.inflight, v)
		p.responded[v] = responded && err == nil
		p.results[v] = text
		p.picker.SetSuffix(v, text, false)
	}()
}

// stopLocked cancels v's test and puts its last result back. Expects p.mu held.
func (p *prober) stopLocked(v string) {
	f, ok := p.inflight[v]
	if !ok {
		return
	}
	f.cancel()
	delete(p.inflight, v)
	p.picker.SetSuffix(v, p.results[v], false)
}

// errTestStopped ends latency tests that made no progress.
var errTestStopped = &userError{headline: "The test stopped answering.",
	advice: advice{"View diagnostics:", []string{"masir logs"}}}

// probeStallLimit is how long latency tests may bring no result at all. Tests shorten it.
var probeStallLimit = limits.Stall

// probeRun is the progress of latency tests that run side by side. The daemon runs a few at a
// time for everyone who asks, so a test that waits its turn isn't stalled while others come
// back.
type probeRun struct{ last atomic.Int64 } // when a result last came, in Unix nanoseconds

// watch returns a context that ends with errTestStopped as its cause once no test of the run
// has had a result for probeStallLimit, counted from now at the earliest. A run has no limit
// as a whole.
func (r *probeRun) watch(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	limit := probeStallLimit
	t := time.NewTimer(limit)
	go func() {
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			idle := time.Since(time.Unix(0, r.last.Load()))
			if idle >= limit {
				cancel(errTestStopped)
				return
			}
			t.Reset(limit - idle)
		}
	}()
	return ctx, func() { cancel(nil) }
}

// probe latency-tests configs of one subscription, reporting each as it finishes. run is what
// it shares its stall limit with.
func probe(ctx context.Context, c pb.DaemonServiceClient, run *probeRun, subID string, cfgIDs []string, report func(cfgID string, l *pb.LatencyResult)) error {
	ctx, stop := run.watch(ctx)
	defer stop()
	stopped := func(err error) error {
		if context.Cause(ctx) == errTestStopped {
			return errTestStopped
		}
		return err
	}
	stream, err := c.TestSubscriptionLatency(ctx, &pb.TestSubscriptionLatencyRequest{SubscriptionId: subID, ConfigIds: cfgIDs})
	if err != nil {
		return stopped(err)
	}
	for {
		res, err := stream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return stopped(err)
		}
		run.last.Store(time.Now().UnixNano())
		report(res.ConfigId, res.Result)
	}
}

func formatBytes(n int64) string { return ui.Bytes(n) }

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// activeKeyErr returns the active key, telling a lookup failure apart from an
// absent selection: ("", nil) means nothing is selected.
func activeKeyErr() (string, error) {
	res, err := call(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.GetActiveConfigResponse, error) {
		return c.GetActiveConfig(ctx, &pb.GetActiveConfigRequest{})
	})
	if err != nil {
		return "", err
	}
	if res.ConfigId == "" {
		return "", nil
	}
	return nodeKey(res.SubscriptionId, res.ConfigId), nil
}

// activeKey is the current selection's "<sub>/<cfg>", or "".
func activeKey() string {
	key, _ := activeKeyErr()
	return key
}
