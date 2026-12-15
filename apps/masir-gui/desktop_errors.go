package main

import (
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
)

func inlineHint(err error, fallback string) string {
	return failure.Hint(err, fallback)
}

func reportError(action string, err error, fallback string) string {
	recordFailure(action, diagnostics.Detail(err))
	return inlineHint(err, fallback)
}

var failureQueue struct {
	sync.Mutex
	entries chan diagnostics.Entry
	dropped int
}

func recordFailure(action, detail string) {
	failureQueue.Lock()
	defer failureQueue.Unlock()
	if failureQueue.entries == nil {
		return
	}
	select {
	case failureQueue.entries <- diagnostics.Entry{Time: time.Now(), Level: "error", Component: "desktop", Action: action, Detail: detail, Version: version}:
	default:
		failureQueue.dropped++
	}
}

const desktopLogName = "masir-gui.log"

func startFailureLog() func() {
	dir, err := paths.ConfigDir()
	if err != nil {
		log.Print("desktop log: ", diagnostics.Redact(err.Error()))
		return func() {}
	}
	return runFailureLog(filepath.Join(dir, desktopLogName))
}

func runFailureLog(path string) func() {
	entries := make(chan diagnostics.Entry, 64)
	done := make(chan struct{})
	failureQueue.Lock()
	failureQueue.entries = entries
	failureQueue.Unlock()
	go func() {
		defer close(done)
		for e := range entries {
			if err := diagnostics.Append(path, e); err != nil {
				log.Print("desktop log: ", diagnostics.Redact(err.Error()))
			}
			failureQueue.Lock()
			dropped := failureQueue.dropped
			failureQueue.dropped = 0
			failureQueue.Unlock()
			if dropped != 0 {
				log.Printf("desktop log: dropped %d entries", dropped)
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			failureQueue.Lock()
			failureQueue.entries = nil
			close(entries)
			failureQueue.Unlock()
			<-done
		})
	}
}
