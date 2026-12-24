package main

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type noticeDetail struct {
	title, hint, action string
	retry               func()
}

// Keep the full accessible message as the identity used to coalesce notices.
func (a *app) actionError(title, hint string, retry func()) {
	a.actionErrorFor(title+". "+hint, title, hint, retry)
}

func (a *app) actionErrorFor(msg, title, hint string, retry func()) {
	if a.noticeDetails == nil {
		a.noticeDetails = make(map[string]noticeDetail)
	}
	detail := noticeDetail{title: title, hint: hint, retry: retry}
	if retry != nil {
		detail.action = "Retry"
	}
	a.noticeDetails[msg] = detail
	a.notifyError(msg)
}

func (a *app) retryFailure(title string, err error, retry func()) {
	if isConnectionDrop(err) {
		a.fail(title, err)
		return
	}
	recordFailure(title, err.Error())
	if status.Code(err) == codes.FailedPrecondition {
		// Permission, selection and broken-rule refusals need a change before retrying.
		retry = nil
	}
	a.actionError(title, inlineHint(err, "try again in a moment"), retry)
}

func (a *app) notify(message string)        { a.queueNotice(message, "info") }
func (a *app) notifyError(message string)   { a.queueNotice(message, "error") }
func (a *app) notifyWarning(message string) { a.queueNotice(message, "warning") }
func (a *app) notifySuccess(message string) { a.queueNotice(message, "success") }

// Keep message identity stable: repeated failures update the existing toast.
func (a *app) queueNotice(message, kind string) {
	if a.noticeTypes == nil {
		a.noticeTypes = make(map[string]string)
	}
	a.noticeTypes[message] = kind
	for _, notice := range a.notices {
		if notice == message {
			return
		}
	}
	a.notices = append(a.notices, message)
	bump(a.uiNotices)
}

func noticeTimeout(kind string) time.Duration {
	switch kind {
	case "error":
		return 8 * time.Second
	case "warning":
		return 6 * time.Second
	default:
		return 4 * time.Second
	}
}

func (a *app) toastViewport(p palette) {
	c := ui.Current()
	ui.ToastViewportBase(func(viewport ui.Element) {
		viewport.Style(s.Position(s.Absolute), s.Bottom(0), s.Left(0), s.Right(0), s.Dynamic(func() s.Attr {
			a.uiNotices.Get()
			if len(a.notices) == 0 {
				return s.Padding(0)
			}
			return s.Padding(12)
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
		padding := s.Padding(8, 10)
		gap := float32(0)
		if notice.Action != "" || notice.Description != "" {
			// The description goes directly below the title, over the whole width.
			gap = 2
		}
		toast.Root.Hidden(func() bool {
			a.uiNotices.Get()
			return len(a.notices) == 0 || a.notices[len(a.notices)-1] != notice.ID
		}).Style(s.Direction(s.Vertical)).Style(s.Width(s.Fill)).Style(s.Shrink(0)).Style(padding).Style(s.Gap(gap)).Style(s.Radius(cardRadius)).Style(s.Background(surface)).Style(s.BorderWidth(1), s.BorderColor(color.Alpha(0.3))).Style(s.Shadow(s.BoxShadow{X: 0, Y: 3, Blur: 12, Spread: 0, Color: s.RGBA(0, 0, 0, 0.16)})).
			Label("Notification: " + title)
		if !a.motion.instant {
			toast.Root.Style(s.Enter(s.Y(6), s.Opacity(0)), s.Exit(s.Y(6), s.Opacity(0)), ui.Animate(&ui.Transition{Animation: appMotion(180 * time.Millisecond), Position: true, Opacity: true, Pose: true}))
		}
		toast.Root.Children(func() {
			hasAction := notice.Action != ""
			stacked := hasAction || notice.Description != ""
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
					height := c.Size().Peek().Height
					messageLimit := height - 64
					if stacked {
						messageLimit = height - 96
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
				close.Style(s.Position(s.Absolute), s.Top(4), s.Right(4), s.Width(22), s.Height(22)) // clear of the action below
				ui.Row().Style(s.Gap(8), s.Align(s.Start), s.NoShrink(true)).Children(func() {
					// Start the description at the icon's left edge and its line at
					// the bottom of the icon, directly under the title.
					ui.ScrollView().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.MaxHeight(max(32, c.Size().Peek().Height-96))).Children(func() {
						label(notice.Description, sizeCaption, 15, 400, p.text).Style(s.NoShrink(true)).Selectable()
					})
					if !hasAction {
						return
					}
					action := toast.ActionButton().Label(notice.Action).Style(
						s.NoShrink(true), s.Padding(4, 10),
						s.Radius(5), s.Background(color.Alpha(0.12)), s.Cursor(s.CursorPointer),
						s.Hover(s.Background(color.Alpha(0.2))),
					)
					action.Children(func() { label(notice.Action, sizeCaption, 16, 500, color) })
				})
			}
		})
	})
}
