package main

import (
	"image/color"
	"os"
	"testing"
)

func TestFaviconQueuedWaitersEachNotified(t *testing.T) {
	png := makeTestPNG(t, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	store := newFaviconStore()
	store.cacheDir = t.TempDir()
	if err := os.Chmod(store.cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store.fetchFn = func(string, int) ([]byte, error) { return png, nil }

	var scheduled []func()
	async := func(fn func()) { scheduled = append(scheduled, fn) }
	dones := map[string]int{}
	done := func(name string) func() { return func() { dones[name]++ } }

	store.lookup("first.example", async, done("first"))
	store.lookup("first.example", async, done("second"))
	store.lookup("second.example", async, done("third"))

	if len(scheduled) != 1 {
		t.Fatalf("scheduled work calls = %d, want 1", len(scheduled))
	}
	scheduled[0]()

	for _, name := range []string{"first", "second", "third"} {
		if dones[name] != 1 {
			t.Errorf("done(%s) called %d times, want 1", name, dones[name])
		}
	}
}
