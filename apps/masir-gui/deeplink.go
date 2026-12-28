package main

import (
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
)

const (
	maxDeeplinkRaw  = 16 << 10
	maxDeeplinkURL  = 8 << 10
	maxDeeplinkName = 256
)

type deeplinkImport struct {
	url      string
	name     string
	interval uint32
}

// parseDeeplink parses a masir:// deep link URL.
// Supported format:
// masir://import?url=[url-encoded-url]&name=[url-encoded-name]&refresh=[number]
// name and refresh are optional.
// refresh is in minutes and minimum to 15.
func parseDeeplink(raw string) (*deeplinkImport, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("empty deeplink")
	}
	if len(raw) > maxDeeplinkRaw {
		return nil, fmt.Errorf("deeplink is too long (%d bytes, max %d)", len(raw), maxDeeplinkRaw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid deeplink URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "masir") {
		return nil, fmt.Errorf("unsupported URL scheme: %q", u.Scheme)
	}

	action := strings.Trim(u.Host, "/")
	if action == "" {
		action = strings.Trim(u.Path, "/")
	}
	if action == "" && u.Opaque != "" {
		action, _, _ = strings.Cut(u.Opaque, "?")
	}
	if !strings.EqualFold(action, "import") {
		return nil, fmt.Errorf("unknown deeplink action: %q", action)
	}

	q := u.Query()
	subURL := strings.TrimSpace(q.Get("url"))
	if subURL == "" {
		return nil, errors.New("missing subscription url in deeplink")
	}
	if len(subURL) > maxDeeplinkURL {
		return nil, fmt.Errorf("subscription url in deeplink is too long (%d bytes, max %d)", len(subURL), maxDeeplinkURL)
	}
	name := strings.TrimSpace(q.Get("name"))
	if len(name) > maxDeeplinkName {
		return nil, fmt.Errorf("subscription name in deeplink is too long (%d bytes, max %d)", len(name), maxDeeplinkName)
	}

	var interval uint32
	if refStr := strings.TrimSpace(q.Get("refresh")); refStr != "" {
		n, err := strconv.ParseInt(refStr, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid refresh parameter: %w", err)
		}
		if n < 15 {
			n = 15
		}
		if n > math.MaxUint32 {
			return nil, fmt.Errorf("refresh parameter is out of range: %s", refStr)
		}
		interval = uint32(n)
	}

	return &deeplinkImport{
		url:      subURL,
		name:     name,
		interval: interval,
	}, nil
}

// startImportSubscription opens the import page with the link's fields filled in. It never
// imports by itself: any web page can open a masir:// link, so the person confirms.
func (a *app) startImportSubscription(subURL, name string, interval uint32) {
	if a.subBusy {
		a.notifyWarning("Another subscription is still being imported")
		return
	}
	if a.path != addSubscriptionPath {
		a.keepRuleDraft() // the link can come while the panel is open on the editor
		a.resetRouter()
		a.openPage(addSubscriptionPath)
	}
	a.subURL = subURL
	a.subName = name
	a.subCustomInterval = interval
	a.subError = ""
	a.subFromLink = true
	a.refreshUI()
}

// openForDeeplink brings the panel up for a link that was clicked somewhere else.
func (s *shell) openForDeeplink() {
	if !s.open {
		s.show()
	} else if s.win != nil {
		s.win.Focus()
	}
}

// openImportSubscription opens the app UI with the import form filled in.
func (s *shell) openImportSubscription(rawURL, name string, interval uint32) {
	s.openForDeeplink()
	s.a.startImportSubscription(rawURL, name, interval)
	s.sync()
}

// openDeeplink does what a link asks for, or says that it can't. The person just left the
// page the link was on, so doing nothing would look like Masir didn't open.
func (s *shell) openDeeplink(rawURL string) {
	dl, err := parseDeeplink(rawURL)
	if err != nil {
		log.Printf("deeplink: %v", err)
		s.openForDeeplink()
		s.a.actionError("This import link isn't valid", "Copy the subscription link and add it here instead.")
		s.sync()
		return
	}
	s.openImportSubscription(dl.url, dl.name, dl.interval)
}

// handleDeeplink opens a link once the app is ready.
func (s *shell) handleDeeplink(rawURL string) {
	mygo.App.WhenReady(func() { s.openDeeplink(rawURL) })
}
