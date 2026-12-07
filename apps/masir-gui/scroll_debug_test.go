package main

import (
	"encoding/csv"
	"fmt"
	"image"
	pal "image/color/palette"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestScrollDebug records a rule filter opening and closing frame by frame,
// with the window following the heights the editor asks for. It writes PNGs,
// a GIF, and a CSV of the scroll and height of every frame to
// MASIR_SCROLL_DEBUG_DIR (default under the temp directory).
//
// It is a tool, not an assertion: run it with
//
//	MASIR_SCROLL_DEBUG=1 go test -run TestScrollDebug -count=1 -v
//
// and read the log, the filmstrip, or scroll.csv. MASIR_SCROLL_FILTER chooses
// the filter (default Websites, the first one that needs the form to scroll).
func TestScrollDebug(t *testing.T) {
	if os.Getenv("MASIR_SCROLL_DEBUG") != "1" {
		t.Skip("set MASIR_SCROLL_DEBUG=1 to record the scroll")
	}
	filter := os.Getenv("MASIR_SCROLL_FILTER")
	if filter == "" {
		filter = "Websites"
	}
	dir := os.Getenv("MASIR_SCROLL_DEBUG_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "masir-scroll-debug")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"scroll.gif", "scroll.csv"} {
		_ = os.Remove(filepath.Join(dir, name))
	}
	for _, glob := range []string{"closed-*.png", "open-*.png", "close-*.png"} {
		if matches, _ := filepath.Glob(filepath.Join(dir, glob)); len(matches) > 0 {
			for _, match := range matches {
				_ = os.Remove(match)
			}
		}
	}

	a := newTestApp(ukServers())
	a.motion.instant = false
	a.frameSize = true
	var pending float32
	a.onHeight = func(h float32) { pending = h }
	tt := newTestUI(a.view, panelWidth, 600)
	tt.SetDark(true)
	sync := func() {
		for pending > 0 {
			h := pending
			pending = 0
			tt.Resize(float32(panelWidth), h)
			tt.Frame()
		}
	}
	// Put the editor on screen and let it settle at its measured height.
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	sync()
	a.newRule()
	tt.Advance(time.Second)
	sync()

	var frames []*image.Paletted
	var delays []int
	rows := [][]string{{"phase", "frame", "window", "editHeight", "scrollY", "scrollMax", "headerY", "viewportTop", "viewportBottom", "target", "start", "hasTarget", "reveal", "expanded"}}
	shot := func(phase string, i int) {
		img := tt.Image()
		b := img.Bounds()
		frame := image.NewPaletted(b, pal.Plan9)
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				frame.Set(x, y, img.At(x, y))
			}
		}
		frames = append(frames, frame)
		delays = append(delays, 8)
		name := filepath.Join(dir, fmt.Sprintf("%s-%03d.png", phase, i))
		f, err := os.Create(name)
		if err == nil {
			_ = png.Encode(f, img)
			f.Close()
		}
		viewport, _ := tt.Find("Rule form")
		header, _ := tt.Find(filter)
		field := func(f float32) string { return strconv.FormatFloat(float64(f), 'f', 1, 32) }
		rows = append(rows, []string{
			phase, strconv.Itoa(i), strconv.Itoa(b.Dy()), field(a.rulePage.editHeight),
			field(a.rulePage.formScroll.Y()), field(a.rulePage.formScroll.MaxY()), field(header.Y),
			field(viewport.Y), field(viewport.Y + viewport.H),
			field(a.rulePage.revealTargetY), field(a.rulePage.revealStartY),
			strconv.FormatBool(a.rulePage.revealHasTarget), strconv.FormatBool(a.rulePage.reveal),
			a.rulePage.expanded,
		})
		t.Logf("%s %02d win=%d edit=%.1f scroll=%.1f/%.1f headerY=%.1f viewport=%.1f..%.1f target=%.1f has=%v reveal=%v open=%q",
			phase, i, b.Dy(), a.rulePage.editHeight, a.rulePage.formScroll.Y(), a.rulePage.formScroll.MaxY(),
			header.Y, viewport.Y, viewport.Y+viewport.H, a.rulePage.revealTargetY,
			a.rulePage.revealHasTarget, a.rulePage.reveal, a.rulePage.expanded)
	}

	shot("closed", 0)
	if err := tt.Click(filter); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 50; i++ {
		tt.Advance(16 * time.Millisecond)
		sync()
		shot("open", i)
	}
	if err := tt.Click(filter); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 50; i++ {
		tt.Advance(16 * time.Millisecond)
		sync()
		shot("close", i)
	}

	gifPath := filepath.Join(dir, "scroll.gif")
	if f, err := os.Create(gifPath); err == nil {
		_ = gif.EncodeAll(f, &gif.GIF{Image: frames, Delay: delays, LoopCount: 0})
		f.Close()
	}
	csvPath := filepath.Join(dir, "scroll.csv")
	if f, err := os.Create(csvPath); err == nil {
		w := csv.NewWriter(f)
		_ = w.WriteAll(rows)
		w.Flush()
		f.Close()
	}
	t.Logf("%d frames in %s (scroll.gif, scroll.csv)", len(frames), dir)
}
