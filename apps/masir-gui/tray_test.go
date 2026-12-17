package main

import (
	"bytes"
	"image/png"
	"testing"

	"github.com/egoist/mygo"
)

func TestTrayIcon(t *testing.T) {
	for _, on := range []bool{false, true} {
		b, err := trayIcon(on)
		if err != nil {
			t.Fatalf("trayIcon(%v): unexpected error: %v", on, err)
		}
		if len(b) == 0 {
			t.Fatalf("trayIcon(%v): returned empty bytes", on)
		}
		img, err := png.Decode(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("trayIcon(%v): failed to decode PNG: %v", on, err)
		}
		bounds := img.Bounds()
		if bounds.Dx() != 32 || bounds.Dy() != 32 {
			t.Errorf("trayIcon(%v): got size %dx%d, want 32x32", on, bounds.Dx(), bounds.Dy())
		}

		var visible, inked bool
		for y := range 32 {
			for x := range 32 {
				r, g, bl, a := img.At(x, y).RGBA()
				if a == 0 {
					continue
				}
				visible = true
				if on {
					// trayGreen: green exceeds both red and blue.
					if g > r && g > bl {
						inked = true
					}
				} else if r == 0 && g == 0 && bl == 0 {
					// A black template: the system draws it white on a dark bar and
					// leaves it black on a light one.
					inked = true
				} else {
					t.Errorf("trayIcon(false): opaque pixel at %d,%d is not black: r=%d g=%d b=%d", x, y, r, g, bl)
				}
			}
		}
		if !visible {
			t.Errorf("trayIcon(%v): icon is completely transparent", on)
		}
		if !inked {
			t.Errorf("trayIcon(%v): icon does not contain expected color", on)
		}
	}
}

func TestTrayMenuItems(t *testing.T) {
	a := newTestApp(ukServers())
	var opened []string
	openURL = func(raw string) error {
		opened = append(opened, raw)
		return nil
	}
	t.Cleanup(func() { openURL = func(string) error { return nil } })

	s := &shell{a: a}
	items := s.trayMenuItems()
	if len(items) != 6 {
		t.Fatalf("menu items = %d, want 6", len(items))
	}
	if items[0].Label != "Open Masir" {
		t.Errorf("item 0 = %q, want Open Masir", items[0].Label)
	}
	if items[1].Label != "Check for Updates" {
		t.Errorf("item 1 = %q, want Check for Updates", items[1].Label)
	}
	if items[2].Type != mygo.MenuItemSeparator {
		t.Errorf("item 2 type = %v, want separator", items[2].Type)
	}
	if items[3].Label != "Star Masir on GitHub" {
		t.Errorf("item 3 = %q, want Star Masir on GitHub", items[3].Label)
	}
	if items[4].Type != mygo.MenuItemSeparator {
		t.Errorf("item 4 type = %v, want separator", items[4].Type)
	}
	if items[5].Role != mygo.RoleQuit {
		t.Errorf("item 5 role = %v, want RoleQuit", items[5].Role)
	}

	items[3].Click(items[3], nil)
	if !a.starHistory.Starred {
		t.Fatal("expected Star Masir on GitHub click to set starred = true")
	}
	if len(opened) != 1 || opened[0] != repoURL {
		t.Fatalf("opened URLs = %v, want [%q]", opened, repoURL)
	}

	after := s.trayMenuItems()
	if after[3].Label != "Masir on GitHub" {
		t.Fatalf("item 3 after starring = %q, want Masir on GitHub", after[3].Label)
	}
	after[3].Click(after[3], nil)
	if len(opened) != 2 || opened[1] != repoURL {
		t.Fatalf("opened URLs after second click = %v, want 2 repoURL clicks", opened)
	}
}
