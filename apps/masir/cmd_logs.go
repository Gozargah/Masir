package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

func recentLogs(rows []*pb.LogEntry, n int) []*pb.LogEntry {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].TimestampMs < rows[j].TimestampMs })
	if n > 0 && len(rows) > n {
		return rows[len(rows)-n:]
	}
	return rows
}

// daemonKey identifies a daemon entry across file reads and stream replay. The
// file reader prefixes the component, while the stream already omits it.
func daemonKey(e *pb.LogEntry) string {
	msg := e.Message
	if strings.HasPrefix(msg, "[") {
		if i := strings.Index(msg, "] "); i > 0 {
			msg = msg[i+2:]
		}
	}
	return fmt.Sprintf("%d\x00%s\x00%s", e.TimestampMs, e.Level, msg)
}

// cleanLogMessage keeps one record on prefixed lines and keeps terminal control
// sequences out of its detail.
func cleanLogMessage(msg string) string {
	msg = ui.StripANSI(msg)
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

// cmdLogs never starts a daemon. The first burst contains the daemon's
// history; an explicit replay-complete marker separates it from live output.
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
		prefix := ui.Dim(t.Format("15:04:05")) + " " + levelText(e.Level) + " "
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
	shownDaemon := map[string]bool{}
	var streamCancel context.CancelFunc = func() {}
	attach := func() (bool, error) {
		c, ok := runningDaemon()
		if !ok {
			return false, nil
		}
		sctx, scancel := context.WithCancel(ctx)
		stream, err := c.StreamLogs(sctx, &pb.StreamLogsRequest{Follow: follow, MinLevel: level})
		if err != nil {
			scancel()
			return false, err
		}
		gen++
		g := gen
		attached, replaying = true, true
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
		return true, nil
	}
	flushLate := func() error {
		var fresh []*pb.LogEntry
		for _, e := range daemonHistory {
			if e == nil {
				continue
			}
			k := daemonKey(e)
			if shownDaemon[k] {
				continue
			}
			shownDaemon[k] = true
			fresh = append(fresh, e)
		}
		daemonHistory = nil
		return flush(fresh, 0)
	}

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
					k := daemonKey(e)
					if shownDaemon[k] {
						continue
					}
					shownDaemon[k] = true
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
			return nil
		case <-tick:
			if err := flush(readLocal(), 0); err != nil {
				return err
			}
			if follow && !attached {
				_, _ = attach()
			}
		case r := <-events:
			if r.gen != gen {
				continue
			}
			if r.done {
				attached = false
				replaying = false
				streamCancel = func() {}
				if live {
					if err := flushLate(); err != nil {
						return err
					}
				} else {
					entries := append(readLocal(), daemonHistory...)
					if !follow && len(entries) == 0 && !jsonOut {
						ui.Info("No log entries yet.")
					}
					for _, e := range daemonHistory {
						shownDaemon[daemonKey(e)] = true
					}
					daemonHistory = nil
					if err := flush(entries, n); err != nil {
						return err
					}
					live = true
					startTicker()
				}
				if !follow {
					if r.err != nil && r.err != io.EOF && ctx.Err() == nil {
						return r.err
					}
					return nil
				}
				continue
			}
			if r.replay {
				replaying = false
				if live {
					if err := flushLate(); err != nil {
						return err
					}
				} else {
					entries := append(readLocal(), daemonHistory...)
					if !follow && len(entries) == 0 && !jsonOut {
						ui.Info("No log entries yet.")
					}
					for _, e := range daemonHistory {
						shownDaemon[daemonKey(e)] = true
					}
					daemonHistory = nil
					if err := flush(entries, n); err != nil {
						return err
					}
					live = true
					startTicker()
				}
				if !follow {
					streamCancel()
					return nil
				}
				continue
			}
			if r.entry == nil {
				continue
			}
			if !live {
				daemonHistory = append(daemonHistory, r.entry)
				continue
			}
			if replaying {
				if !shownDaemon[daemonKey(r.entry)] {
					daemonHistory = append(daemonHistory, r.entry)
				}
				continue
			}
			k := daemonKey(r.entry)
			if shownDaemon[k] {
				continue
			}
			shownDaemon[k] = true
			if err := printEntry(r.entry); err != nil {
				return err
			}
		}
	}
}
