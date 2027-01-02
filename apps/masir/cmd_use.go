package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

func cmdUse(a args) error {
	all, err := loadNodes()
	if err != nil {
		return err
	}
	if len(all) == 0 {
		return advised("There are no subscriptions yet.", "Add one:", "masir sub add <url>")
	}

	var key, reason string
	countWin := true
	asJSON := a.boolean("json", false)
	switch {
	case a.boolean("fastest", false):
		key, err = fastest(all, asJSON)
		reason = "fastest"
	case a.arg(0) != "":
		s, cfg, err := resolveNode(all, a.arg(0))
		if err != nil {
			return err
		}
		key = nodeKey(s.sub.Id, cfg.Id)
		reason = "id"
		countWin = cfg.GetLatency().GetError() == ""
	case asJSON:
		// JSON mode never opens the picker: it draws on stdout and would
		// corrupt the document. fail() reports on stderr, keeping stdout
		// empty for the consumer.
		return fail("pass a proxy id or --fastest when using --json (ids: `masir sub list --nodes`)")
	case !ui.Interactive():
		return advised("Without a terminal, pass a proxy id, or --fastest.", "The ids are listed by:", "masir sub list --nodes")
	default:
		key, countWin, err = pickNode(all, "Choose active outbound configuration", activeKey())
		reason = "interactive"
	}
	if err != nil {
		return err
	}
	if asJSON {
		name, err := switchConfig(all, key, reason, true)
		if err != nil {
			return err
		}
		b, err := marshalUse(key, name, reason)
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	}
	return selectNode(all, key, "Active outbound switched to", reason, countWin)
}

// marshalUse renders `use --json`: the selection just made, in the same
// active shape as `sub list --json`.
func marshalUse(key, name, reason string) ([]byte, error) {
	subID, cfgID := splitKey(key)
	return json.MarshalIndent(map[string]any{
		"active": map[string]string{"subscriptionId": subID, "configId": cfgID},
		"name":   name,
		"reason": reason,
	}, "", "  ")
}

// switchConfig runs the SelectConfig RPC and returns the chosen config's
// display name — the shared step behind `use`'s human and JSON output.
func switchConfig(all []subNodes, key, reason string, asJSON bool) (string, error) {
	subID, cfgID := splitKey(key)
	rpcCall := call[*pb.SelectConfigResponse]
	if asJSON {
		rpcCall = callOnce[*pb.SelectConfigResponse]
	}
	if _, err := rpcCall(func(ctx context.Context, c pb.DaemonServiceClient) (*pb.SelectConfigResponse, error) {
		return c.SelectConfig(ctx, &pb.SelectConfigRequest{SubscriptionId: subID, ConfigId: cfgID, Reason: reason})
	}); err != nil {
		return "", err
	}
	_, cfg, _ := findNode(all, key)
	if cfg == nil {
		return "", nil
	}
	return cfg.Name, nil
}

func selectNode(all []subNodes, key, verb, reason string, countWin bool) error {
	name, err := switchConfig(all, key, reason, false)
	if err != nil {
		return err
	}
	_, cfgID := splitKey(key)
	ui.Success(fmt.Sprintf("%s %q [%s].", verb, ui.Visual(name), cfgID))

	st, err := currentStatus()
	if err != nil {
		return err
	}
	switch {
	case !st.Settings.GetPower() && !st.ProxyRunning:
		ui.Info("masir is off; turn it on with `masir connect`.")
	case st.Settings.GetFallback() == pb.Fallback_FALLBACK_DIRECT:
		ui.Info("Unmatched traffic goes direct; send it through this proxy with `masir mode proxy`.")
	}
	if countWin && healthyForStar(st) && key == nodeKey(st.ActiveSubscriptionId, st.ActiveConfigId) {
		starWin(false)
	}
	return nil
}

// fastest tests every config and returns the quickest one's key. quiet keeps
// stdout clean for JSON output: no spinner frames, no outcome line — the
// spinner's Stop writes to stdout and would corrupt the JSON document.
func fastest(all []subNodes, quiet bool) (string, error) {
	c, err := daemon()
	if err != nil {
		return "", err
	}
	total := 0
	for _, s := range all {
		total += len(s.configs)
	}
	var sp *ui.Spinner
	if !quiet {
		sp = ui.Spin(fmt.Sprintf("Testing %d proxies", total))
	}

	var (
		mu       sync.Mutex
		done     int
		best     string
		bestMs   int64 = -1
		bestName string
		firstErr error
		wg       sync.WaitGroup
		run      probeRun // one for all the subscriptions, which are tested at once
	)
	names := make(map[string]string, total)
	for _, s := range all {
		for _, cfg := range s.configs {
			names[nodeKey(s.sub.Id, cfg.Id)] = cfg.Name
		}
	}
	for _, s := range all {
		ids := make([]string, len(s.configs))
		for i, cfg := range s.configs {
			ids[i] = cfg.Id
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := probe(appCtx, c, &run, s.sub.Id, ids, func(cfgID string, l *pb.LatencyResult) {
				mu.Lock()
				defer mu.Unlock()
				done++
				if sp != nil {
					sp.Message(fmt.Sprintf("Testing proxies... %d/%d", done, total))
				}
				if l.Error == "" && (bestMs < 0 || l.LatencyMs < bestMs) {
					best, bestMs, bestName = nodeKey(s.sub.Id, cfgID), l.LatencyMs, names[nodeKey(s.sub.Id, cfgID)]
				}
			})
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if appCtx.Err() != nil {
		if sp != nil {
			sp.Fail("Cancelled.")
		}
		return "", appCtx.Err()
	}
	if best == "" {
		if firstErr != nil {
			if sp != nil {
				sp.Fail(message(firstErr))
				return "", errReported
			}
			return "", firstErr
		}
		return "", fastestFailure(sp)
	}
	if sp != nil {
		sp.Stop(fmt.Sprintf("Fastest: %s (%dms)", ui.Visual(bestName), bestMs))
	}
	return best, nil
}

// fastestFailure reports "no proxy responded": the spinner prints it when one
// is running and errReported says so; quiet mode (JSON) has no spinner, so the
// error travels back for report() to print — exit 1 must name its reason.
func fastestFailure(sp *ui.Spinner) error {
	if sp == nil {
		return fail("No proxy responded.")
	}
	sp.Fail("No proxy responded.")
	return errReported
}
