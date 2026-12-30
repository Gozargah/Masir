//go:build !windows

package service

import "testing"

func TestRCPid(t *testing.T) {
	for raw, want := range map[string]int{
		"4321": 4321, "4321\n": 4321, "": 0, "masird": 0,
		"1": 0, "0": 0, "-7": 0, // signalling any of these would reach far more than masir
	} {
		if got := rcPid([]byte(raw)); got != want {
			t.Errorf("rcPid(%q) = %d, want %d", raw, got, want)
		}
	}
}
