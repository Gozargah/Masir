//go:build !windows

package service

import "testing"

// Between a crash and its restart the service is activating: what its daemon left is still
// the service's.
func TestAServiceThatComesBackHasNotEnded(t *testing.T) {
	for state, want := range map[string]bool{
		"inactive": true, "failed": true,
		"active": false, "activating": false, "deactivating": false, "reloading": false, "maintenance": false, "": false,
	} {
		if got := endedState(state); got != want {
			t.Errorf("endedState(%q) = %v", state, got)
		}
	}
}
