package main

import (
	"os"
	"regexp"
	"slices"
	"testing"
)

// README has the one table of exit codes: all of exit_code.go, and nothing else.
func TestExitCodesAreInTheTable(t *testing.T) {
	find := func(file, expr string) []string {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var codes []string
		for _, m := range regexp.MustCompile(expr).FindAllSubmatch(text, -1) {
			codes = append(codes, string(m[1]))
		}
		slices.Sort(codes)
		return codes
	}
	want := append(find("exit_code.go", `(?m)^\texit\w+ += (\d+)`), "0", "1", "130")
	slices.Sort(want)
	if len(want) < 10 || len(slices.Compact(slices.Clone(want))) != len(want) {
		t.Fatalf("exit_code.go has %v", want)
	}
	if got := find("../../README.md", `(?m)^\| (\d+) \|`); !slices.Equal(got, want) {
		t.Errorf("README's table has %v, exit_code.go %v", got, want)
	}
}
