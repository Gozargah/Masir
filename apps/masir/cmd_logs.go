package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// A privileged daemon serves its own history over the authenticated stream.
// Only the user-owned files are read directly by the CLI.
type clientLog struct {
	path   string
	info   os.FileInfo
	seen   map[time.Time]int
	warned bool
}

func (l *clientLog) read() ([]*pb.LogEntry, error) {
	info, err := os.Lstat(l.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if l.info != nil && os.SameFile(info, l.info) && l.info.Size() == info.Size() && l.info.ModTime().Equal(info.ModTime()) {
		return nil, nil
	}
	entries, err := diagnostics.Recent(l.path, 1000)
	if err != nil {
		return nil, err
	}
	seen := make(map[time.Time]int, len(entries))
	var out []*pb.LogEntry
	for _, e := range entries {
		seen[e.Time]++
		if seen[e.Time] <= l.seen[e.Time] {
			continue
		}
		out = append(out, &pb.LogEntry{TimestampMs: e.Time.UnixMilli(), Level: e.Level, Message: "[" + e.Component + "] " + e.Action + ": " + e.Detail})
	}
	l.info, l.seen = info, seen
	return out, nil
}

func filterLogs(rows []*pb.LogEntry, level string) []*pb.LogEntry {
	rank := func(l string) int {
		switch l {
		case "debug":
			return 0
		case "warn", "warning":
			return 2
		case "error":
			return 3
		default:
			return 1
		}
	}
	if level == "" {
		return rows
	}
	out := rows[:0]
	for _, r := range rows {
		if rank(r.Level) >= rank(level) {
			out = append(out, r)
		}
	}
	return out
}

// recentLogs sorts rows and returns the last n entries. n == 0 returns none
// (`--lines 0`); a negative n means no limit (new entries while following).
func recentLogs(rows []*pb.LogEntry, n int) []*pb.LogEntry {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].TimestampMs < rows[j].TimestampMs })
	if n >= 0 && len(rows) > n {
		return rows[len(rows)-n:]
	}
	return rows
}

// daemonKey identifies a daemon occurrence across file reads and stream replay.
// The file reader prefixes the component, while the stream already omits it.
// Messages are hashed so retained deduplication state stays small.
func daemonKey(e *pb.LogEntry) string {
	msg := strings.TrimPrefix(e.Message, "[daemon] ")
	sum := sha256.Sum256([]byte(msg))
	return fmt.Sprintf("%d\x00%s\x00%x", e.TimestampMs, e.Level, sum[:16])
}

const daemonHistoryWindow = 1000

// daemonWindow remembers the most recent shown daemon occurrences. Counts keep
// duplicate messages with the same timestamp distinct while replaying history.
type daemonWindow struct {
	limit  int
	counts map[string]int
	ring   []string
	next   int
}

func newDaemonWindow(limit int) *daemonWindow {
	return &daemonWindow{limit: limit, counts: map[string]int{}, ring: make([]string, 0, limit)}
}

func (w *daemonWindow) count(key string) int { return w.counts[key] }

func (w *daemonWindow) add(key string) {
	if len(w.ring) < w.limit {
		w.ring = append(w.ring, key)
	} else {
		old := w.ring[w.next]
		if w.counts[old] <= 1 {
			delete(w.counts, old)
		} else {
			w.counts[old]--
		}
		w.ring[w.next] = key
		w.next = (w.next + 1) % w.limit
	}
	w.counts[key]++
}

// rpcPrefix is what gRPC puts before an error's own words.
var rpcPrefix = regexp.MustCompile(`rpc error: code = \w+ desc = `)

// cleanLogMessage keeps one record on prefixed lines and keeps terminal control
// sequences out of its detail.
func cleanLogMessage(msg string) string {
	msg = rpcPrefix.ReplaceAllString(ui.StripANSI(msg), "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n':
			return r
		case r == '\t' || unicode.IsControl(r):
			return ' '
		}
		return r
	}, msg)
}

// logTime is an entry's time of day, with the date when that isn't today.
func logTime(t, now time.Time) string {
	if t.Format(time.DateOnly) != now.Format(time.DateOnly) {
		return t.Format(time.DateTime)
	}
	return t.Format(time.TimeOnly)
}

// cmdLogs never starts a daemon. The daemon's history is merged with the user
// logs before switching to live output; newer daemons mark the replay boundary,
// while older daemons use an EOF-delimited history stream.
func cmdLogs(a args) error {
	level, err := logLevelFilter(a.str("level"))
	if err != nil {
		return err
	}
	n, err := logLines(a.str("lines"))
	if err != nil {
		return err
	}
	follow, jsonOut := a.boolean("follow", true), a.boolean("json", false)
	ctx, cancel := context.WithCancel(appCtx)
	defer cancel()
	dir, _ := paths.ConfigDirNoCreate()
	var local []*clientLog
	if dir != "" {
		for _, file := range []string{"masir-gui.log", "masir-cli.log"} {
			local = append(local, &clientLog{path: filepath.Join(dir, file)})
		}
	}
	readLocal := func() []*pb.LogEntry {
		var entries []*pb.LogEntry
		for _, l := range local {
			rows, err := l.read()
			if err != nil {
				if !l.warned {
					fmt.Fprintln(os.Stderr, "Could not read", filepath.Base(l.path))
					l.warned = true
				}
				continue
			}
			l.warned = false
			entries = append(entries, rows...)
		}
		return entries
	}
	enc := json.NewEncoder(os.Stdout)
	printEntry := func(e *pb.LogEntry) error {
		t := time.UnixMilli(e.TimestampMs)
		if jsonOut {
			return enc.Encode(struct {
				Time    string `json:"time"`
				Level   string `json:"level"`
				Message string `json:"message"`
			}{t.Format(time.RFC3339), e.Level, e.Message})
		}
		prefix := ui.Dim(logTime(t, time.Now())) + " " + levelText(e.Level) + " "
		for _, line := range strings.Split(cleanLogMessage(e.Message), "\n") {
			if _, err := fmt.Printf("%s%s\n", prefix, ui.Visual(line)); err != nil {
				return err
			}
		}
		return nil
	}
	flush := func(entries []*pb.LogEntry, limit int) error {
		for _, e := range recentLogs(filterLogs(entries, level), limit) {
			if err := printEntry(e); err != nil {
				return err
			}
		}
		return nil
	}

	type streamResult struct {
		entry  *pb.LogEntry
		replay bool
		done   bool
		err    error
		gen    int
	}
	events := make(chan streamResult, 128)
	gen := 0
	attached, replaying, live := false, false, false
	var daemonHistory []*pb.LogEntry
	shown := newDaemonWindow(daemonHistoryWindow)
	replaySeen := map[string]int{}
	var streamCancel context.CancelFunc = func() {}
	var legacyPending map[string]int
	// Set while the history is on its way: see startStreamWithin.
	var historyRead func() error

	var ticker *time.Ticker
	var tick <-chan time.Time
	startTicker := func() {
		if ticker == nil && follow {
			ticker = time.NewTicker(time.Second)
			tick = ticker.C
		}
	}
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()

	processHistory := func(fresh []*pb.LogEntry, initial bool) error {
		for _, e := range fresh {
			shown.add(daemonKey(e))
		}
		if initial && !live {
			entries := append(readLocal(), fresh...)
			if !follow && len(entries) == 0 && !jsonOut {
				ui.Info("No log entries yet.")
			}
			if err := flush(entries, n); err != nil {
				return err
			}
			live = true
			startTicker()
			return nil
		}
		if len(fresh) == 0 {
			return nil
		}
		return flush(fresh, -1)
	}

	startStream := func(stream pb.DaemonService_StreamLogsClient, scancel context.CancelFunc) {
		gen++
		g := gen
		streamCancel = scancel
		go func() {
			defer scancel()
			for {
				res, err := stream.Recv()
				if err != nil {
					select {
					case events <- streamResult{done: true, err: err, gen: g}:
					case <-ctx.Done():
					}
					return
				}
				result := streamResult{gen: g, entry: res.GetEntry(), replay: res.GetReplayComplete()}
				select {
				case events <- result:
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	attach := func() (bool, error) {
		c, ok := runningDaemon()
		if !ok {
			return false, nil
		}
		gctx, gcancel := context.WithTimeout(ctx, rpcTimeoutShort)
		statusRes, statusErr := c.GetStatus(gctx, &pb.GetStatusRequest{})
		gcancel()
		markerSupported := statusErr == nil && statusRes.GetStatus().GetLogReplayMarker()

		if follow && !markerSupported {
			// Older daemons don't send a replay marker: collect the history to its
			// explicit EOF, then follow with at most one replayed entry to skip.
			sctx, started, scancel := startStreamWithin(ctx)
			stream, err := c.StreamLogs(sctx, &pb.StreamLogsRequest{Follow: false, MinLevel: level})
			if err != nil {
				if silent := started(); silent != nil {
					err = silent
				}
				scancel()
				return false, err
			}
			var snapshot []*pb.LogEntry
			for {
				res, err := stream.Recv()
				if err != nil {
					if errors.Is(err, io.EOF) || sctx.Err() != nil {
						break
					}
					scancel()
					return false, err
				}
				if res.GetReplayComplete() {
					continue
				}
				if e := res.GetEntry(); e != nil {
					snapshot = append(snapshot, e)
				}
			}
			silent := started() // what did come is shown all the same
			scancel()
			seen := map[string]int{}
			var fresh []*pb.LogEntry
			for _, e := range snapshot {
				k := daemonKey(e)
				seen[k]++
				if seen[k] > shown.count(k) {
					fresh = append(fresh, e)
				}
			}
			if err := processHistory(fresh, !live); err != nil {
				return false, err
			}
			if silent != nil && ctx.Err() == nil {
				return false, silent
			}
			sctx, scancel = context.WithCancel(ctx) // what is followed has no limit
			stream, err = c.StreamLogs(sctx, &pb.StreamLogsRequest{Follow: true, Lines: 0, MinLevel: level})
			if err != nil {
				scancel()
				return false, err
			}
			legacyPending = nil
			if len(snapshot) > 0 {
				legacyPending = make(map[string]int, len(snapshot))
				for _, e := range snapshot {
					legacyPending[daemonKey(e)]++
				}
			}
			attached, replaying = true, false
			replaySeen = map[string]int{}
			startStream(stream, scancel)
			return true, nil
		}

		// Either the history ends the stream, or a marker ends the history.
		sctx, started, scancel := startStreamWithin(ctx)
		stream, err := c.StreamLogs(sctx, &pb.StreamLogsRequest{Follow: follow, MinLevel: level, ReplayMarker: markerSupported})
		if err != nil {
			if silent := started(); silent != nil {
				err = silent
			}
			scancel()
			return false, err
		}
		historyRead = started
		attached, replaying = true, markerSupported
		legacyPending = nil
		replaySeen = map[string]int{}
		startStream(stream, scancel)
		return true, nil
	}

	connected, err := attach()
	if err != nil {
		return err
	}
	if !connected {
		initial := readLocal()
		if dir != "" {
			dl := clientLog{path: filepath.Join(dir, "masir-daemon.log")}
			if rows, err := dl.read(); err == nil {
				for _, e := range rows {
					shown.add(daemonKey(e))
					initial = append(initial, e)
				}
			}
		}
		if !jsonOut {
			fmt.Fprintf(os.Stderr, "Daemon offline. Startup output: %s\n", daemonLogPath())
		}
		if !follow || !a.has("follow") {
			return flush(initial, n)
		}
		if err := flush(initial, n); err != nil {
			return err
		}
		live = true
		startTicker()
	}

	if follow && ui.Interactive() {
		fmt.Fprintln(os.Stderr, ui.Dim("Following Masir logs. Ctrl-C to stop."))
	}

	for {
		select {
		case <-ctx.Done():
			if ui.Interactive() {
				fmt.Fprintln(os.Stderr) // the terminal shows ^C without ending the line
			}
			return nil
		case <-tick:
			if err := flush(readLocal(), -1); err != nil {
				return err
			}
			if follow && !attached {
				_, _ = attach()
			}
		case r := <-events:
			if r.gen != gen {
				continue
			}
			// A history that didn't all come is shown as far as it got. The first one also
			// ends the command; a later one is asked for again.
			first := !live
			var silent error
			if (r.done || r.replay) && historyRead != nil {
				silent, historyRead = historyRead(), nil
			}
			if r.done {
				attached = false
				replaying = false
				streamCancel = func() {}
				if err := processHistory(daemonHistory, !live); err != nil {
					return err
				}
				daemonHistory = nil
				if silent != nil && (first || !follow) && ctx.Err() == nil {
					return silent
				}
				if !follow {
					if r.err != nil && !errors.Is(r.err, io.EOF) && ctx.Err() == nil {
						return r.err
					}
					return nil
				}
				continue
			}
			if r.replay {
				replaying = false
				if err := processHistory(daemonHistory, !live); err != nil {
					return err
				}
				daemonHistory = nil
				if !follow {
					streamCancel()
					return nil
				}
				continue
			}
			if r.entry == nil {
				continue
			}
			if legacyPending != nil {
				k := daemonKey(r.entry)
				if legacyPending[k] > 0 {
					legacyPending[k]--
					if legacyPending[k] == 0 {
						delete(legacyPending, k)
					}
					if len(legacyPending) == 0 {
						legacyPending = nil
					}
					continue
				}
				// The replayed snapshot has ended; this and later entries are new.
				legacyPending = nil
			}
			if !live {
				daemonHistory = append(daemonHistory, r.entry)
				continue
			}
			if replaying {
				k := daemonKey(r.entry)
				replaySeen[k]++
				if replaySeen[k] <= shown.count(k) {
					continue
				}
				daemonHistory = append(daemonHistory, r.entry)
				continue
			}
			k := daemonKey(r.entry)
			shown.add(k)
			if err := printEntry(r.entry); err != nil {
				return err
			}
		}
	}
}
