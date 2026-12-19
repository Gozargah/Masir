package main

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
	"io"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Flags are drawn, not typed: Windows' emoji font has no flag glyphs, and some Linux
// systems have no emoji font at all. The drawings are the 4x3 SVGs of lipis/flag-icons
// (see resources/flags.LICENSE.txt), packed to keep them one small file.
//
//go:embed flags.json.gz
var flagFiles []byte

var (
	flagOnce      sync.Once
	flagSrc       map[string]string
	flagSVG       sync.Map // upper-case code -> *ui.SVG
	flagMenuIcons sync.Map // upper-case code, or "globe" -> *mygo.MenuIcon
)

// flagData returns the SVG source of a country's flag, by its two-letter code.
func flagData(code string) string {
	flagOnce.Do(loadFlagFiles)
	if strings.EqualFold(code, "uk") {
		code = "gb"
	}
	return flagSrc[strings.ToLower(code)]
}

// loadFlagFiles unpacks the flag drawings once, at launch, rather than in the first frame
// that shows one.
func loadFlagFiles() {
	r, err := gzip.NewReader(bytes.NewReader(flagFiles))
	if err != nil {
		return
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		return
	}
	_ = json.Unmarshal(data, &flagSrc)
}

func init() { flagOnce.Do(loadFlagFiles) }

// flagDrawing returns the flag of a two-letter code, parsed once, or nil when the app has
// no drawing for it.
func flagDrawing(code string) *ui.SVG {
	code = flagCode(code)
	if code == "" {
		return nil
	}
	if v, ok := flagSVG.Load(code); ok {
		svg, _ := v.(*ui.SVG)
		return svg
	}
	src := flagData(code)
	if src == "" {
		return nil
	}
	svg, err := ui.ParseSVG([]byte(src))
	if err != nil {
		return nil
	}
	flagSVG.Store(code, svg)
	return svg
}

// flagMenuIcon is the menu icon for a server's flag. The same icon is reused across menu
// rebuilds so MyGo decodes each drawing once; a server without a flag gets the globe.
func flagMenuIcon(flag string) *mygo.MenuIcon {
	code := flagCode(flag)
	key := code
	if key == "" {
		key = "globe"
	}
	if v, ok := flagMenuIcons.Load(key); ok {
		return v.(*mygo.MenuIcon)
	}
	var icon *mygo.MenuIcon
	if code != "" {
		if svg := flagDrawing(code); svg != nil {
			icon, _ = mygo.NewMenuIconSVG(svg, false)
		}
	}
	if icon == nil {
		icon, _ = mygo.NewMenuIconSVG(iconGlobe, true)
	}
	if icon == nil {
		return nil
	}
	actual, _ := flagMenuIcons.LoadOrStore(key, icon)
	return actual.(*mygo.MenuIcon)
}

// flagElement draws a flag as a square icon of side size, as the tiles and badges that
// hold one are square: a 4:3 drawing fills it by cropping its sides. flag may be a flag
// emoji (as the server names use) or a two-letter code (as the rules use); when the app has
// no drawing, the emoji itself is drawn, and the system's fonts do what they can with it.
func flagElement(flag string, size float32) ui.Element {
	return flagElementSize(flag, size, size)
}

// flagElementSize also supports the uncropped 4:3 flag in the main config picker.
func flagElementSize(flag string, width, height float32) ui.Element {
	if svg := flagDrawing(flagCode(flag)); svg != nil {
		// Its corners curve like its tile's, so it sits in the tile as a picture in a
		// frame rather than a sharp rectangle in a rounded one.
		return ui.Image(svg).Fit(ui.Cover).Style(s.Width(width), s.Height(height)).Style(s.Radius(height * 0.22))
	}
	return ui.Box().Style(s.Width(width), s.Height(height)).Style(s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
		ui.Text(flag).Style(s.FontSize(height*0.75), s.FixedLineHeight(height*0.75))
	})
}
