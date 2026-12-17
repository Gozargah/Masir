package main

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// updateControlWidth is the whole control: the blue button and the small action beside it.
// The button keeps the same width when it becomes a progress bar.
var updateControlWidth = tw(44.5)

// updateControlKey is everything the control's look and actions depend on. The
// download percentage is not here: it is bound inside the body, so a progress
// tick does not remount the button or drop its tooltip.
type updateControlKey struct {
	phase       updatePhase
	block       installBlock
	parts       int
	bundleOffer bool
	bundleSync  bool
	unitPending bool
	serviceBusy bool
	err         string
	tip         string
}

func (a *app) updateControlKey() updateControlKey {
	a.uiRevision.Get()
	a.uiStatus.Get()
	a.uiUpdates.Get()
	st := &a.updates.state
	return updateControlKey{
		phase:       st.phase,
		block:       st.block,
		parts:       st.parts,
		bundleOffer: st.bundleOffer,
		bundleSync:  st.bundleSync,
		unitPending: st.unitPending,
		serviceBusy: a.serviceBusy,
		err:         st.err,
		tip:         a.updateTooltip(),
	}
}

// updateStatusParts splits a download label into its phase text and percentage.
func updateStatusParts(text string, phase updatePhase) (status, percentage string) {
	switch phase {
	case updateDownloading, updateAppDownloading, updatePaused, updateAppPaused:
		if at := strings.LastIndex(text, " "); at >= 0 && strings.HasSuffix(text, "%") {
			return strings.TrimSuffix(text[:at], " ·"), text[at+1:]
		}
	}
	return text, ""
}

// updateControl draws the update button, its progress bar, and the small ignore or cancel
// action beside it. Both the footer and Settings use it.
func (a *app) updateControl(p palette, fill bool) {
	ui.DynamicOn(a.updateControlKey, func(updateControlKey) {
		xSlot, gap := tw(5), tw(1)
		mainW := updateControlWidth - xSlot - gap
		h := tw(6)
		r := tw(2)

		main := ui.ButtonBase().Key("update").Style(s.Height(h), s.Radius(r), s.NoShrink(true), s.Cursor(s.CursorPointer), s.Overflow(s.Clip), s.Align(s.Center), s.Justify(s.SpaceBetween))
		main.Disabled(a.serviceBusy).Style(s.Disabled(s.Opacity(0.5)))
		if fill {
			main.Style(s.Grow(1)).Style(s.Basis(0)).Style(s.MinWidth(0))
		} else {
			main.Style(s.Width(mainW))
		}
		_, icon, bg, fg := a.updateLook(p)
		labelSize := float32(sizeCaption)
		switch a.updates.state.phase {
		case updateDownloading, updateAppDownloading, updatePaused, updateAppPaused:
			labelSize = sizeMicro
		}
		main.Style(s.Background(bg)).Label(func() string { a.uiUpdates.Get(); return a.updateLabel() })
		// The label says "Part 1/2"; the tooltip says what that part is, with the room the
		// footer does not have.
		if tip := a.updateTooltip(); tip != "" {
			main.Tooltip(tip)
		}
		if fg.A > 0 {
			main.Style(s.TextColor(fg))
		}
		if a.updates.state.phase == updateAvailable {
			main.Style(s.Shadow(s.BoxShadow{X: 0, Y: 1, Blur: 3, Spread: 0, Color: p.accent.Alpha(0.35)}))
		}
		if a.updates.state.phase == updateAvailable || a.updates.state.phase == updateReady || a.updates.state.phase == updateFailed {
			main.Style(s.Hover(s.Background(p.accentHover)))
			if a.updates.state.phase == updateFailed {
				main.Style(s.Background(p.errorSurface))
			}
		}
		main.Children(func() {
			switch a.updates.state.phase {
			case updateAvailable, updateFailed:
			case updateDownloading, updatePaused, updateAppDownloading, updateAppPaused:
				ui.Box().Style(s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Left(0), s.Width(func() s.Length {
					a.uiUpdates.Get()
					pct := a.updatePercent()
					if pct <= 0 {
						return s.Percent(0)
					}
					return s.Percent(float32(max(pct, 3)))
				}), s.Background(p.accent))
			default:
				// An indeterminate phase: a short filled lead-in and a spinner are enough.
				ui.Box().Style(s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Left(0), s.Width(s.Percent(0)), s.Background(p.accent))
			}
			ui.Row().Style(s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Left(0), s.Right(0), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(tw(1)), s.Padding(0, tw(2), 0, tw(2))).Children(func() {
				ui.Text(func() string {
					a.uiUpdates.Get()
					status, _ := updateStatusParts(a.updateLabel(), a.updates.state.phase)
					return status
				}).Style(s.FontSize(labelSize), s.FixedLineHeight(15), s.FontWeight(500), s.TextColor(fg), s.SingleLine(true))
				ui.Row().Style(s.Align(s.Center), s.Gap(tw(1)), s.NoShrink(true)).Children(func() {
					if a.updates.state.phase == updateDownloading || a.updates.state.phase == updatePaused ||
						a.updates.state.phase == updateAppDownloading || a.updates.state.phase == updateAppPaused {
						ui.Show(func() bool {
							a.uiUpdates.Get()
							_, percentage := updateStatusParts(a.updateLabel(), a.updates.state.phase)
							return percentage != ""
						}, func() {
							ui.Text(func() string {
								a.uiUpdates.Get()
								_, percentage := updateStatusParts(a.updateLabel(), a.updates.state.phase)
								return percentage
							}).Style(s.FontSize(labelSize), s.FixedLineHeight(15), s.FontWeight(500), s.TextColor(fg), s.FontFeatures("tnum"), s.SingleLine(true), s.NoShrink(true))
						})
					}
					if icon != nil {
						ui.Icon(icon).Style(s.FontSize(11), s.TextColor(fg), s.NoShrink(true))
					}
				})
			})
		})

		main.OnClick(func() {
			defer a.refreshUI()
			switch a.updates.state.phase {
			case updateReady:
				a.confirmInstall()
			case updateAvailable:
				a.startUpdate()
			case updateDownloading, updateAppDownloading:
				a.pauseUpdate()
			case updatePaused, updateAppPaused:
				a.resumeUpdate()
			case updateFailed:
				a.retryUpdate()
			}
		})
		// The small slot is always there, so showing the X never makes the footer jump.
		ui.Box().Style(s.Width(xSlot), s.Height(h), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
			switch a.updates.state.phase {
			case updateAvailable, updateFailed:
				iconButton("update-ignore", iconX, "Ignore this update", p, iconXS, variantGhost, 11).OnClick(func() { defer a.refreshUI(); a.ignoreUpdate() })
			case updatePaused, updateAppPaused, updateReady:
				iconButton("update-stop", iconStop, "Cancel the update", p, iconXS, variantGhost, 10).OnClick(func() { defer a.refreshUI(); a.cancelUpdate() })
			}
		})
	})
}

// updateLook returns the control's label, trailing icon, background and foreground.
func (a *app) updateLook(p palette) (text string, icon *ui.SVG, bg, fg s.Color) {
	text, fg = a.updateLabel(), s.Hex("#ffffff")
	bg = p.accent
	switch a.updates.state.phase {
	case updateReady:
		icon = iconRefresh
	case updateAvailable:
		icon = iconDownload
		if a.updates.state.bundleOffer {
			icon = iconRefresh
		}
	case updateDownloading:
		icon, bg = iconPause, p.accentHover
	case updatePaused:
		icon, bg = iconPlay, p.accentHover
	case updateAppDownloading:
		icon, bg = iconPause, p.accentHover
	case updateAppPaused:
		icon, bg = iconPlay, p.accentHover
	case updateStarting, updateVerifying, updateInstalling, updateRestarting, updateAppInstalling, updateAuthorizing:
		icon, bg = nil, p.accentHover // the filled lead-in shows movement
	case updateFailed:
		icon = iconRefresh
		bg, fg = p.errorSurface, p.errorC
	}
	if text == "" {
		text = fmt.Sprintf("Update %d%%", a.updatePercent())
	}
	return
}
