package main

import (
	"testing"
)

func TestCenteredPageHeadersHaveBalancedVerticalSpacing(t *testing.T) {
	for _, tc := range []struct {
		name           string
		path           pagePath
		title, content string
		inset          float32
	}{
		{"subscriptions", subscriptionsPath, "Subscriptions", "Open marzban", 1},
		{"details", subscriptionDetailsPath, "Subscription", "marzban", 0},
		{"edit", editSubscriptionPath, "Edit Subscription", "NAME", 1 + 10},
		{"add", addSubscriptionPath, "Add Config", "LABEL (OPTIONAL)", 1 + tw(2)},
		{"settings", settingsPath, "Settings", "ADVANCED", 0},
		{"troubleshooting", troubleshootingPath, "Troubleshooting", "Result", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newTestApp(ukServers())
			a.subscriptionPage.id = "s1"
			a.refreshUI()
			pg := pageOf(tc.path)
			tt := newTestUI(func() { pg.build(a, paletteFor()) }, float32(panelWidth), pg.height)
			tt.Frame()
			title, ok := tt.Find(tc.title)
			if !ok {
				t.Fatal("missing page title")
			}
			content, ok := tt.Find(tc.content)
			if !ok {
				t.Fatal("missing page content")
			}
			above := title.Y
			below := content.Y - tc.inset - (title.Y + title.H)
			if abs32(above-below) > 1 {
				t.Fatalf("unbalanced title spacing: above=%v below=%v", above, below)
			}
		})
	}
}

func TestSubscriptionListKeepsScrollbarOutsideCards(t *testing.T) {
	a := newTestApp(ukServers())
	tt := newTestUI(func() { a.subscriptionsView(paletteFor()) }, float32(panelWidth), 520)
	tt.Frame()
	list, ok := tt.Find("Subscription list")
	if !ok {
		t.Fatal("missing list")
	}
	card, ok := tt.Find("Open marzban")
	if !ok {
		t.Fatal("missing card")
	}
	if gap := list.X + list.W - card.X - card.W; gap < pageInset-1 {
		t.Fatalf("no scrollbar gutter beside cards: %v", gap)
	}
}
