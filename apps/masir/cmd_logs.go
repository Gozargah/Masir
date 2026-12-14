package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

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

// cmdLogs never starts a daemon. The first burst contains the daemon's
// history. Merge it with user logs before switching to live output.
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
	var local []*clientLog
	if dir, err := paths.ConfigDirNoCreate(); err == nil {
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
		_, err := fmt.Printf("%s %s %s\n", ui.Dim(t.Format("15:04:05")), levelText(e.Level), ui.Visual(e.Message))
		return err
	}
	history := readLocal()
	c, ok := runningDaemon()
	if !ok {
		if dir, err := paths.ConfigDirNoCreate(); err == nil {
			l := clientLog{path: filepath.Join(dir, "masir-daemon.log")}
			if rows, err := l.read(); err == nil {
				history = append(history, rows...)
			}
		}
		if !jsonOut {
			fmt.Fprintf(os.Stderr, "Daemon offline. Startup output: %s\n", daemonLogPath())
		}
	}
	type result struct {
		entry *pb.LogEntry
		err   error
	}
	events := make(chan result, 64)
	if ok {
		stream, err := c.StreamLogs(ctx, &pb.StreamLogsRequest{Follow: follow, Lines: uint32(n), MinLevel: level})
		if err != nil {
			return err
		}
		go func() {
			for {
				r, err := stream.Recv()
				select {
				case events <- result{r.GetEntry(), err}:
				case <-ctx.Done():
					return
				}
				if err != nil {
					return
				}
			}
		}()
	} else {
		events = nil
	}
	flush := func() error {
		for _, e := range recentLogs(filterLogs(history, level), n) {
			if err := printEntry(e); err != nil {
				return err
			}
		}
		history = nil
		return nil
	}
	if !ok && (!follow || !a.has("follow")) {
		return flush()
	}
	if follow && ui.Interactive() {
		fmt.Fprintln(os.Stderr, ui.Dim("Following Masir logs. Ctrl-C to stop."))
	}
	var ready <-chan time.Time
	var tick <-chan time.Time
	if follow {
		ready = time.After(200 * time.Millisecond)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		tick = ticker.C
	}
	live := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ready:
			if err := flush(); err != nil {
				return err
			}
			live = true
		case <-tick:
			for _, e := range recentLogs(filterLogs(readLocal(), level), 0) {
				if err := printEntry(e); err != nil {
					return err
				}
			}
		case r := <-events:
			if r.err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if !live {
					if len(history) == 0 && !jsonOut && !follow {
						ui.Info("No log entries yet.")
					}
					if err := flush(); err != nil {
						return err
					}
				}
				if r.err == io.EOF {
					return nil
				}
				return r.err
			}
			if r.entry == nil {
				continue
			}
			if live {
				if err := printEntry(r.entry); err != nil {
					return err
				}
			} else {
				history = append(history, r.entry)
			}
		}
	}
}
