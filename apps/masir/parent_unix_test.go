//go:build !windows && !linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var realAccountAbove = accountAbove

// A ps that gives no answer is not "nobody started this": root's command is refused.
func TestAnUnansweredPsRefusesRoot(t *testing.T) {
	stubMachine(t, "", "")
	stubRoot(t, true, "")
	t.Setenv("DOAS_USER", "")
	stuck := filepath.Join(t.TempDir(), "ps")
	if err := os.WriteFile(stuck, []byte("#!/bin/sh\ntrap '' TERM INT HUP\nexec /bin/sleep 600\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	path, limit, silent, above := psPath, psLimit, psSilent.Load(), accountAbove
	t.Cleanup(func() {
		psPath, psLimit, accountAbove = path, limit, above
		psSilent.Store(silent)
	})
	psPath, psLimit = stuck, time.Second
	psSilent.Store(false)
	accountAbove = realAccountAbove
	soon(t, func() {
		if rootIsPerson() {
			t.Error("root was taken to be the person")
		}
		ue, _ := asUserError(clientRefusal("masir status"))
		if ue == nil || !strings.Contains(ue.headline, "didn't say who started it") {
			t.Errorf("refusal: %+v", ue)
		}
	})
}
