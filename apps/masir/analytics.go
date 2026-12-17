package main

import (
	"context"
	"encoding/json"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	"github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/paths"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// Hooks for tests; production uses the real UI and marker writer.
var (
	analyticsNote       = ui.Note
	markAnalyticsNotice = analytics.MarkNoticeShown
	eventRunningDaemon  = runningDaemon
)

// maybeAnalyticsNotice shows the anonymous analytics notice once per install on the
// first interactive command. It is skipped when analytics is off. The daemon sends
// nothing until this has been shown, so this is what switches analytics on.
func maybeAnalyticsNotice() {
	if !ui.Interactive() {
		return
	}
	showAnalyticsNotice()
}

func showAnalyticsNotice() {
	dir, err := paths.ConfigDirNoCreate()
	if err != nil || analytics.NoticeShown(dir) {
		return
	}
	if !analytics.ConsentAllowed(dir, version) {
		return
	}
	dir, err = paths.ConfigDir()
	if err != nil || analytics.NoticeShown(dir) {
		return
	}
	// Render the notice first: if writing the marker fails, showing it again on the
	// next command is safe, while marking before rendering could enable telemetry
	// the person never saw.
	analyticsNote("masir sends anonymous usage and error data to improve it.\n"+
		"Turn it off with `masir settings set analytics off`.",
		ui.Yellow("▲ Anonymous analytics"))
	_ = markAnalyticsNotice(dir)
}

// captureEvent sends an event through a running daemon, or spools it for later.
func captureEvent(name string, props map[string]any) {
	if !analyticsAllowedCLI() {
		return
	}
	if props == nil {
		props = map[string]any{}
	}
	props["event_id"] = analytics.EventID()
	createdAt := time.Now().UTC().Truncate(time.Millisecond)
	raw, err := json.Marshal(props)
	if err != nil {
		return
	}
	if c, ok := eventRunningDaemon(); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		_, callErr := c.CaptureEvent(ctx, &pb.CaptureEventRequest{
			Event:          name,
			PropertiesJson: string(raw),
			TimestampMs:    createdAt.UnixMilli(),
		})
		cancel()
		if callErr == nil {
			return
		}
	}
	dir, err := paths.ConfigDir()
	if err != nil {
		return
	}
	_ = analytics.WriteSpool(dir, analytics.Event{
		ID:         props["event_id"].(string),
		Event:      name,
		Properties: props,
		CreatedAt:  createdAt,
	})
}

func errorProps(err error) map[string]any {
	props := map[string]any{"error_kind": errorKind(err)}
	if code := status.Code(err); code != codes.OK && code != codes.Unknown {
		props["grpc_code"] = code.String()
	}
	if reason := errorReason(err); reason != "" {
		props["error_reason"] = reason
	}
	props["error_fingerprint"] = analytics.Fingerprint(message(err))
	return props
}

func errorKind(err error) string {
	if err == errReported {
		return "reported"
	}
	return analytics.ErrorKind(err)
}

// analyticsAllowedCLI is the offline spooling gate: analytics is allowed by settings
// and environment, the notice was shown, and an explicit well-formed settings.json
// exists. Missing or malformed offline settings fail closed.
func analyticsAllowedCLI() bool {
	dir, err := paths.ConfigDirNoCreate()
	if err != nil {
		return false
	}
	return analytics.AllowedStrict(dir, version)
}

// analyticsEnabledCLI reports whether the consent policy allows analytics without
// checking the notice marker, failing closed on missing or malformed settings.
func analyticsEnabledCLI() bool {
	dir, err := paths.ConfigDirNoCreate()
	if err != nil {
		return false
	}
	return analytics.ConsentAllowedStrict(dir, version)
}
