package analytics

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ReadFileFunc reads one file for the consent checks. The daemon passes its pinned
// userfs reader when privileged; plain clients pass os.ReadFile.
type ReadFileFunc func(string) ([]byte, error)

// StartupFailure only writes a consent-gated local event. It never starts a
// daemon or sends a network request; a healthy daemon may deliver it later.
func StartupFailure(dir, version, component, stage string, err error) {
	if err == nil || !Allowed(dir, version) {
		return
	}
	msg := SanitizeMessage(err.Error())
	_ = WriteSpool(dir, Event{Event: "daemon_start_failed", Properties: map[string]any{
		"origin_component": component, "origin_app_version": version, "source": component,
		"stage": stage, "outcome": "failure", "success": false, "error_message": msg,
		"error_fingerprint": fingerprintSanitized(msg),
	}, CreatedAt: time.Now().UTC()})
}

// Allowed is shared by offline clients; explicit opt-out and notice always win.
// A settings.json that does not exist yet falls back to the default-enabled
// setting once the notice has been shown; malformed or unreadable files fail
// closed. Callers that must require an explicit settings file use AllowedStrict.
func Allowed(dir, version string) bool {
	return allowed(os.ReadFile, dir, version, false)
}

// AllowedStrict is Allowed but treats a missing settings file as a denial. It
// is used by the CLI before spooling events offline.
func AllowedStrict(dir, version string) bool {
	return allowed(os.ReadFile, dir, version, true)
}

// AllowedWith is Allowed using a caller-supplied file reader (for pinned daemon reads).
func AllowedWith(read ReadFileFunc, dir, version string) bool {
	return allowed(read, dir, version, false)
}

// AllowedStrictWith is AllowedStrict using a caller-supplied file reader.
func AllowedStrictWith(read ReadFileFunc, dir, version string) bool {
	return allowed(read, dir, version, true)
}

// ConsentAllowed checks the environment, development-build guard and settings.json,
// but not the notice marker. The CLI uses it to decide whether to display the
// notice on a fresh install.
func ConsentAllowed(dir, version string) bool {
	return consentAllowed(os.ReadFile, dir, version, false)
}

// ConsentAllowedStrict is ConsentAllowed but treats a missing settings file as a denial.
func ConsentAllowedStrict(dir, version string) bool {
	return consentAllowed(os.ReadFile, dir, version, true)
}

// ConsentAllowedWith is ConsentAllowed using a caller-supplied file reader.
func ConsentAllowedWith(read ReadFileFunc, dir, version string) bool {
	return consentAllowed(read, dir, version, false)
}

func allowed(read ReadFileFunc, dir, version string, requireSettings bool) bool {
	if !NoticeShownWith(read, dir) {
		return false
	}
	return consentAllowed(read, dir, version, requireSettings)
}

func consentAllowed(read ReadFileFunc, dir, version string, requireSettings bool) bool {
	if v := os.Getenv("DO_NOT_TRACK"); v != "" && v != "0" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MASIR_ANALYTICS"))) {
	case "off", "0", "false", "no":
		return false
	case "on", "1", "true", "yes":
	default:
		if version == "dev" {
			return false
		}
	}
	raw, err := read(filepath.Join(dir, "settings.json"))
	if err != nil {
		if requireSettings {
			return false
		}
		if errors.Is(err, fs.ErrNotExist) {
			return true
		}
		return false
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return false
	}
	rawAnalytics, ok := obj["analytics"]
	if !ok {
		return true
	}
	if bytes.Equal(bytes.TrimSpace(rawAnalytics), []byte("null")) {
		return false
	}
	var enabled bool
	if json.Unmarshal(rawAnalytics, &enabled) != nil {
		return false
	}
	return enabled
}
