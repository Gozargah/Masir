package main

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// palette holds the colors of the design, light and dark: the same tokens the panel has
// always used, as translucent surfaces over the system's material.
type palette struct {
	// Text hierarchy.
	text, muted, tertiary, quaternary s.Color
	// Surfaces and layers.
	card, cardHover, cardActive              s.Color
	elevated, popup, subdued, inset          s.Color
	listHeader                               s.Color // opaque, for a pinned header over scrolling rows
	borderSubtle, borderDefault, borderFocus s.Color
	// Status.
	healthy, healthySurface   s.Color
	switchOn                  s.Color // control fill stays vivid independently of readable status text
	degraded, degradedSurface s.Color
	errorC, errorSurface      s.Color
	errorBorder               s.Color
	neutral, neutralSurface   s.Color
	// Destinations and accent.
	direct, directSurface s.Color
	pinned, pinnedSurface s.Color
	favourite             s.Color
	accent, accentHover   s.Color
	accentSurface         s.Color
	// Scroll bar thumb.
	scrollbar, scrollbarHover s.Color
	dark                      bool
}

var (
	darkPalette = palette{
		dark: true,
		text: s.Hex("#f5f5f7"), muted: s.RGBA(255, 255, 255, 0.65), tertiary: s.RGBA(255, 255, 255, 0.56), quaternary: s.RGBA(255, 255, 255, 0.25),
		card: s.RGBA(255, 255, 255, 0.07), cardHover: s.RGBA(255, 255, 255, 0.05), cardActive: s.RGBA(255, 255, 255, 0.08),
		elevated: s.RGBA(42, 42, 46, 0.98), popup: s.Hex("#232325"), subdued: s.RGBA(0, 0, 0, 0.25), inset: s.RGBA(255, 255, 255, 0.06),
		listHeader:   s.Hex("#1f1f21"),
		borderSubtle: s.RGBA(255, 255, 255, 0.05), borderDefault: s.RGBA(255, 255, 255, 0.10), borderFocus: s.Hex("#0a84ff"),
		switchOn: s.Hex("#00d688"), healthy: s.Hex("#00d688"), healthySurface: s.RGBA(0, 192, 120, 0.16),
		degraded: s.Hex("#ff9f0a"), degradedSurface: s.RGBA(255, 149, 0, 0.16),
		errorC: s.Hex("#ff453a"), errorSurface: s.RGBA(255, 69, 58, 0.16), errorBorder: s.RGBA(255, 69, 58, 0.25),
		neutral: s.Hex("#8e8e93"), neutralSurface: s.RGBA(255, 255, 255, 0.08),
		direct: s.Hex("#94a3b8"), directSurface: s.RGBA(148, 163, 184, 0.15),
		pinned: s.Hex("#a9d4ff"), pinnedSurface: s.RGBA(20, 53, 84, 0.88),
		favourite: s.Hex("#ffd60a"),
		accent:    s.Hex("#0a84ff"), accentHover: s.Hex("#0066d6"), accentSurface: s.RGBA(10, 132, 255, 0.15),
		scrollbar: s.RGBA(255, 255, 255, 0.28), scrollbarHover: s.RGBA(255, 255, 255, 0.45),
	}
	lightPalette = palette{
		text: s.Hex("#20242b"), muted: s.RGBA(20, 24, 32, 0.76), tertiary: s.RGBA(20, 24, 32, 0.68), quaternary: s.RGBA(20, 24, 32, 0.4),
		card: s.RGBA(255, 255, 255, 0.60), cardHover: s.RGBA(20, 24, 32, 0.06), cardActive: s.RGBA(20, 24, 32, 0.10),
		elevated: s.RGBA(250, 251, 253, 0.98), popup: s.Hex("#f8f9fb"), subdued: s.RGBA(20, 24, 32, 0.045), inset: s.RGBA(20, 24, 32, 0.05),
		listHeader:   s.Hex("#e4e7eb"),
		borderSubtle: s.RGBA(20, 24, 32, 0.08), borderDefault: s.RGBA(20, 24, 32, 0.13), borderFocus: s.Hex("#0066d6"),
		switchOn: s.Hex("#009e64"), healthy: s.Hex("#006b44"), healthySurface: s.RGBA(0, 130, 80, 0.10),
		degraded: s.Hex("#8b4a00"), degradedSurface: s.RGBA(220, 150, 0, 0.13),
		errorC: s.Hex("#b01d1d"), errorSurface: s.RGBA(220, 38, 38, 0.10), errorBorder: s.RGBA(190, 30, 30, 0.20),
		neutral: s.Hex("#68707c"), neutralSurface: s.RGBA(20, 24, 32, 0.065),
		direct: s.Hex("#475569"), directSurface: s.RGBA(100, 116, 139, 0.10),
		pinned: s.Hex("#005fc7"), pinnedSurface: s.RGBA(0, 100, 210, 0.10),
		favourite: s.Hex("#d99a00"),
		accent:    s.Hex("#0066d6"), accentHover: s.Hex("#0059bd"), accentSurface: s.RGBA(0, 100, 210, 0.12),
		scrollbar: s.RGBA(20, 24, 32, 0.32), scrollbarHover: s.RGBA(20, 24, 32, 0.48),
	}
)

func paletteFor() palette {
	c := ui.Current()
	if c.Theme().Dark {
		return darkPalette
	}
	return lightPalette
}

// Sizes of the panel, in DIPs.
const (
	panelWidth  = 300
	panelRadius = 14
	cardRadius  = 9.75 // rounded-xl

	// The type scale.
	sizeTitle   = 14
	sizeBody    = 13
	sizeSubhead = 12
	sizeCaption = 11
	sizeMicro   = 10

	// Heights of the screens that don't size themselves to their content.
	settingsHeight         = 520
	onboardingHeight       = 464
	addSubscriptionHeight  = 268
	renameServerHeight     = 196
	subscriptionEditHeight = 342 // first-layout estimate; the form reports its actual height

	// defaultPanelHeight is how tall the main page opens before it has ever drawn: the
	// closed page at the current layout. The height the last launch drew replaces it.
	defaultPanelHeight = 172
	// The same for the main page with a notice where the servers and rules would be: no
	// servers yet, and a list that couldn't be loaded.
	noServersPanelHeight  = 291
	listFailedPanelHeight = 276
)

// tw converts Tailwind spacing units to DIPs: the design sets its root font size to 13px, so
// a unit (0.25rem) is 3.25 and p-2.5, gap-1.5 and w-7 are not what they are at 16px.
func tw(n float32) float32 { return n * 3.25 }

// The motion of the design: 200ms on CSS's "ease"-like curve for the accordions and the
// pages, and a springier curve for the switch.
const motionDuration = 200 * time.Millisecond

// pageMotionDuration is how long the router keeps both pages of a change
// built. The app places them with its own page spring, which settles in about
// 170ms; this leaves room for a blocked frame or two before the router drops
// the page going out.
const pageMotionDuration = 300 * time.Millisecond

var (
	easeApp    = ui.CubicBezier(0.25, 0.1, 0.25, 1)
	easeSwitch = ui.CubicBezier(0.3, 0.7, 0.2, 1)
)

func appMotion(d time.Duration) ui.Animation { return ui.Animation{Duration: d, Ease: easeApp} }

// tuneTheme makes scroll bars belong to the panel: thin, and in the palette's own color
// rather than the stock one. The theme is copied so the change is the app's only.
func (a *app) tuneTheme(p palette) {
	c := ui.Current()
	t := *c.Theme()
	if t.ScrollbarWidth == 4 && t.Scrollbar == p.scrollbar {
		return
	}
	t.ScrollbarWidth = 4
	t.Scrollbar = p.scrollbar
	c.SetTheme(&t)
}
