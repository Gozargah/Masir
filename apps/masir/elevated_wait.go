package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
)

// Waiting for the copy of masir that Windows ran as Administrator. Its prompt was answered
// by then: Windows starts the copy only after that.
var (
	// elevatedLimit is how long it has. Tests shorten it.
	elevatedLimit = 2 * time.Minute
	// importLimit is for the desktop update's import, which allows itself four minutes.
	importLimit = 4*time.Minute + limits.Grace
)

// awaitElevated waits until ended says the elevated masir is gone, asking it in short waits
// so that quitting is noticed, and returns what that masir wrote to result.
func awaitElevated(ctx context.Context, limit time.Duration, result string, ended func(time.Duration) (bool, error)) error {
	deadline := time.Now().Add(limit)
	for {
		done, err := ended(200 * time.Millisecond)
		if err != nil {
			return err
		}
		if done || !time.Now().Before(deadline) {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	b, err := os.ReadFile(result)
	if err != nil { // it left, or is still there, without saying how it went
		return fail("the administrator helper didn't finish")
	}
	if msg := strings.TrimSpace(string(b)); msg != "ok" {
		return errors.New(msg)
	}
	return nil
}
