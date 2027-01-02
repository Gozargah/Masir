package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWaitingForTheAdministratorHelper(t *testing.T) {
	result := filepath.Join(t.TempDir(), "result")
	running := func(d time.Duration) (bool, error) { time.Sleep(time.Millisecond); return false, nil }
	gone := func(time.Duration) (bool, error) { return true, nil }
	const unfinished = "administrator helper didn't finish"

	// One that never ends, and one that left without a word.
	for name, ended := range map[string]func(time.Duration) (bool, error){"hangs": running, "left": gone} {
		soon(t, func() {
			err := awaitElevated(context.Background(), 50*time.Millisecond, result, ended)
			if err == nil || !strings.Contains(err.Error(), unfinished) {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
	for said, want := range map[string]string{"ok\n": "", "no room\n": "no room"} {
		if err := os.WriteFile(result, []byte(said), 0o600); err != nil {
			t.Fatal(err)
		}
		err := awaitElevated(context.Background(), time.Minute, result, gone)
		if want == "" && err != nil || want != "" && (err == nil || err.Error() != want) {
			t.Errorf("%q: %v", said, err)
		}
	}
}
