package main

import (
	"bytes"
	"image/png"
	"runtime"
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

		var hasColor, hasAlpha bool
		for y := range 32 {
			for x := range 32 {
				c := img.At(x, y)
				_, _, _, a := c.RGBA()
				if a > 0 {
					hasAlpha = true
				}
				if on {
					r, g, bl, _ := c.RGBA()
					// Check for non-zero green component corresponding to trayGreen
					if g > r && g > bl {
						hasColor = true
					}
				} else if runtime.GOOS != "darwin" {
					r, g, bl, _ := c.RGBA()
					if bl > r && bl > g {
						hasColor = true
					}
				} else {
					hasColor = true
				}
			}
		}
		if !hasAlpha {
			t.Errorf("trayIcon(%v): icon is completely transparent", on)
		}
		if !hasColor {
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
