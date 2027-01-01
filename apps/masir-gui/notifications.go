package main

import (
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// notice is one message in a.notices, which holds the ids in the order they were raised.
type notice struct {
	title, hint, kind string
	timeout           time.Duration // in place of the kind's, if set
	// rev changes each time the message is raised, so a repeat shows anew.
	rev uint64
	// sent names the toast showing it, or 0. A toast that was replaced must not take
	// the notice away as it closes.
	sent uint64
}

// routine says the notice only confirms something. A problem is a warning or an error.
func (n *notice) routine() bool { return n.kind != "error" && n.kind != "warning" }

func (a *app) actionError(title, hint string) {
	a.actionErrorFor(title+". "+hint, title, hint)
}

// actionErrorFor names the notice by id, so repeated failures share one toast.
func (a *app) actionErrorFor(id, title, hint string) {
	a.raiseNotice(id, notice{title: title, hint: hint, kind: "error"})
}

func (a *app) notify(message string)        { a.queueNotice(message, "info") }
func (a *app) notifyError(message string)   { a.queueNotice(message, "error") }
func (a *app) notifyWarning(message string) { a.queueNotice(message, "warning") }
func (a *app) notifySuccess(message string) { a.queueNotice(message, "success") }

// notifyBriefly confirms a click whose result may be out of sight, in a word or two.
func (a *app) notifyBriefly(message string) {
	a.raiseNotice(message, notice{title: message, kind: "success", timeout: 1200 * time.Millisecond})
}

func (a *app) queueNotice(message, kind string) {
	a.raiseNotice(message, notice{title: message, kind: kind})
}

// raiseNotice shows a message. Raising it again shows it anew. A confirmation replaces the
// one before it, and nobody is there to read one while the panel is hidden; a problem
// waits for the panel to open.
func (a *app) raiseNotice(id string, n notice) {
	if n.routine() {
		if a.isPanelHidden() {
			return
		}
		for _, other := range slices.Clone(a.notices) {
			if a.noticeByID[other].routine() {
				a.dropNotice(other)
			}
		}
	}
	a.dropNotice(id)
	a.noticeSeq++
	n.rev = a.noticeSeq
	if a.noticeByID == nil {
		a.noticeByID = make(map[string]*notice)
	}
	a.noticeByID[id] = &n
	a.notices = append(a.notices, id)
	bump(a.uiNotices)
}

func (a *app) dropNotice(id string) {
	delete(a.noticeByID, id)
	a.notices = slices.DeleteFunc(a.notices, func(v string) bool { return v == id })
}

// noticeShown reports whether this notice is on screen: the newest problem is, and so is
// the newest confirmation, which never covers a problem.
func (a *app) noticeShown(id string) bool {
	n := a.noticeByID[id]
	if n == nil {
		return false
	}
	for _, other := range slices.Backward(a.notices) {
		if a.noticeByID[other].routine() == n.routine() {
			return other == id
		}
	}
	return false
}

func (a *app) isPanelHidden() bool { return a.panelHidden != nil && a.panelHidden() }

// forgetSeenNotices drops what was on screen as the panel closed, so the next open doesn't
// replay it. A problem that hadn't shown yet stays for that open.
func (a *app) forgetSeenNotices() {
	var seen []string
	for _, id := range a.notices {
		if n := a.noticeByID[id]; n.routine() || (n.sent != 0 && a.noticeShown(id)) {
			seen = append(seen, id)
		}
	}
	for _, id := range seen {
		a.dropNotice(id)
	}
	for _, n := range a.noticeByID {
		a.noticeSeq++
		n.rev, n.sent = a.noticeSeq, 0
	}
	bump(a.uiNotices)
}

// leaveNotices takes down the toasts of the page being left, so a message for the page that
// opens is raised after the change. A problem raised while the panel is hidden hasn't shown
// yet, and waits for it to open.
func (a *app) leaveNotices() {
	shown := false
	for _, id := range slices.Clone(a.notices) {
		if a.noticeByID[id].sent != 0 {
			a.dropNotice(id)
			shown = true
		}
	}
	if shown {
		bump(a.uiNotices)
	}
}

// watchNotices keeps the window's toasts the same as a.notices. While the panel is hidden
// it shows none: their time would pass with nobody looking.
func (a *app) watchNotices() {
	c := ui.Current()
	delivered := map[string]uint64{} // the revision each toast shows
	ui.Watch(a.uiNotices.Get, func(uint64, uint64) {
		hidden := a.isPanelHidden()
		for id := range delivered {
			n := a.noticeByID[id]
			if n != nil && !hidden {
				continue
			}
			if n != nil {
				n.sent = 0
			}
			delete(delivered, id)
			c.CloseToast(id)
		}
		if hidden {
			return
		}
		for _, id := range slices.Clone(a.notices) {
			n := a.noticeByID[id]
			if delivered[id] == n.rev {
				continue
			}
			delivered[id] = n.rev
			a.noticeSeq++
			sent := a.noticeSeq
			n.sent = sent
			c.CloseToast(id) // a repeat goes last, where the newest shows
			timeout := n.timeout
			if timeout == 0 {
				timeout = noticeTimeout(n.kind)
			}
			c.AddToast(ui.Toast{ID: id, Title: n.title, Description: n.hint, Type: n.kind, Timeout: timeout, OnClose: func() {
				if now := a.noticeByID[id]; now == nil || now.sent != sent {
					return
				}
				delete(delivered, id)
				a.dropNotice(id)
				bump(a.uiNotices)
			}})
		}
	})
}

func noticeTimeout(kind string) time.Duration {
	switch kind {
	case "error":
		return 6 * time.Second
	case "warning":
		return 4 * time.Second
	default:
		return 2 * time.Second
	}
}

// toastInset is the room under the toasts. They stay clear of a page's footer, which holds
// the controls a message is often about.
func (a *app) toastInset() float32 {
	switch a.path {
	case mainPath:
		return mainFooterInset + mainFooterHeight + 8
	case onboardingPath:
		return onboardingInset + onboardingControl + 8 + 8
	default:
		return 12
	}
}

func (a *app) toastViewport(p palette) {
	c := ui.Current()
	ui.ToastViewportBase(func(viewport ui.Element) {
		viewport.Style(s.Position(s.Absolute), s.Bottom(0), s.Left(0), s.Right(0), s.Dynamic(func() s.Attr {
			a.uiNotices.Get()
			a.uiRevision.Get() // the page, and so its footer
			if len(a.notices) == 0 {
				return s.Padding(0)
			}
			return s.Of(s.Bottom(a.toastInset()), s.Padding(0, 12))
		}), s.Align(s.Stretch), s.Gap(8))
	}, func(toast ui.ToastParts) {
		notice := toast.Toast
		title, icon, color := "Notice", iconInfo, p.accent
		switch notice.Type {
		case "error":
			title, icon, color = "Error", iconBan, p.errorC
		case "warning":
			title, icon, color = "Warning", iconWarning, p.degraded
		case "success":
			title, icon, color = "Done", iconCheck, p.healthy
		}
		tint := float32(0.06)
		if p.dark {
			tint = 0.12
		}
		surface := p.popup.Mix(color, tint)
		problem := notice.Type == "error" || notice.Type == "warning"
		gap := float32(0)
		if notice.Description != "" {
			// The description goes directly below the title, over the whole width.
			gap = 2
		}
		toast.Root.Hidden(func() bool {
			a.uiNotices.Get()
			return !a.noticeShown(notice.ID)
		}).Style(s.Shrink(0)).Style(s.Background(surface)).Style(s.BorderWidth(1), s.BorderColor(color.Alpha(0.3))).Style(s.Shadow(s.BoxShadow{X: 0, Y: 3, Blur: 12, Spread: 0, Color: s.RGBA(0, 0, 0, 0.16)})).
			Label("Notification: " + title)
		if !a.motion.instant {
			toast.Root.Style(s.Enter(s.Y(6), s.Opacity(0)), s.Exit(s.Y(6), s.Opacity(0)), ui.Animate(&ui.Transition{Animation: appMotion(180 * time.Millisecond), Position: true, Opacity: true, Pose: true}))
		}
		if !problem {
			// A confirmation is a pill as wide as its words. It goes in two seconds or less, so a
			// click is enough to be rid of it sooner.
			toast.Root.Style(s.Direction(s.Horizontal), s.AlignSelf(s.Center), s.Align(s.Center), s.Gap(5), s.Padding(5, 11, 5, 9), s.Radius(14), s.Cursor(s.CursorPointer)).OnClick(toast.Dismiss)
			toast.Root.Children(func() {
				ui.Icon(icon).Label("Notification status icon").Style(s.FontSize(12), s.TextColor(color), s.NoShrink(true))
				label(notice.Title, sizeSubhead, 16, 400, p.text).Style(s.MinWidth(0), s.Shrink(1), s.MaxLines(2))
			})
			return
		}
		toast.Root.Style(s.Direction(s.Vertical), s.Width(s.Fill), s.Padding(8, 10), s.Gap(gap), s.Radius(cardRadius))
		toast.Root.Children(func() {
			stacked := notice.Description != ""
			titleRow := ui.Row().Style(s.Gap(4), s.Align(s.Start), s.NoShrink(true))
			if stacked {
				// Reserve the dismiss button's column without letting its 24px
				// target stretch the title row away from the description.
				titleRow.Style(s.PaddingEnd(28))
			}
			newClose := func() ui.Element {
				close := toast.CloseButton().Label("Dismiss notification").Style(s.Width(24), s.Height(24)).Style(s.Radius(5)).Style(s.Shrink(0)).Style(s.Cursor(s.CursorPointer)).Style(s.Align(s.Center), s.Justify(s.Center))
				close.Style(s.Hover(s.Background(color.Alpha(0.12))))
				close.Children(func() {
					ui.Icon(iconX).Style(s.FontSize(12), s.TextColor(p.muted))
				})
				return close
			}
			titleRow.Children(func() {
				// Center the message group beside the dismiss target when it is
				// one line high. Inside the group, keep the icon on the first line.
				ui.Row().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.AlignSelf(s.Center), s.Align(s.Start), s.Gap(4)).Children(func() {
					ui.Box().Style(s.Width(12), s.NoShrink(true)).Children(func() {
						// A typographic strut uses this engine's actual first-line
						// metrics, including fonts taller than the requested leading.
						label("\u00a0", sizeSubhead, 12, 400, p.text).Style(s.Opacity(0)).Role(ui.RoleNone)
						ui.Box().Style(s.Position(s.Absolute), s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
							statusIcon := ui.Icon(icon).Label("Notification status icon").Style(s.FontSize(12), s.TextColor(color))
							if notice.Description != "" {
								// Match the visible top of the bold title.
								statusIcon.Style(s.Y(2))
							}
						})
					})
					height := c.Size().Peek().Height - a.toastInset()
					messageLimit := height - 52
					if stacked {
						messageLimit = height - 84
					}
					ui.ScrollView().Label("Notification message").Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.MaxHeight(max(32, messageLimit))).ScrollbarInsets(s.Pad(0, 0, 0)).Children(func() {
						ui.Column().Style(s.Gap(2), s.NoShrink(true)).Children(func() {
							if notice.Description != "" {
								label(notice.Title, sizeSubhead, 16, 600, p.text).Selectable()
							} else {
								label(notice.Title, sizeSubhead, 12, 400, p.text).Selectable()
							}
						})
					})
				})
				if !stacked {
					newClose()
				}
			})
			if stacked {
				// The dismiss target sits in the corner over the reserved column;
				// out of the flow it cannot add leading between title and description.
				close := newClose()
				close.Style(s.Position(s.Absolute), s.Top(4), s.Right(4))
				ui.Row().Style(s.NoShrink(true)).Children(func() {
					// Start the description at the icon's left edge and its line at
					// the bottom of the icon, directly under the title.
					ui.ScrollView().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.MaxHeight(max(32, c.Size().Peek().Height-a.toastInset()-84))).Children(func() {
						label(notice.Description, sizeCaption, 15, 400, p.text).Style(s.NoShrink(true)).Selectable()
					})
				})
			}
		})
	})
}
