package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"runtime"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	coreanalytics "github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/service"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/analytics"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

const (
	// rpcFailure methods are high-frequency reads/streams; tracking them would drown
	// the useful events.
	rpcMethodPrefix = "/masir.daemon.v1.DaemonService/"
)

var ignoredRPCs = map[string]bool{
	"GetStatus": true, "WatchStatus": true, "StreamLogs": true, "CaptureEvent": true,
	"TestLatency": true, "CancelLatencyTest": true, "TestSubscriptionLatency": true,
	"WatchUpdate": true,
}

// Only explicit user actions get attempt/outcome pairs. Successful status reads,
// list refreshes, streams, and latency batches must stay quiet, and so must CheckUpdate:
// the app asks whenever its window opens, mostly to hear that nothing is new.
var measuredRPCs = map[string]bool{
	"SetPower": true, "SetFallback": true, "SetTunEnabled": true, "UpdateSettings": true,
	"StartTunTrial": true, "EndTunTrial": true,
	"AddRouting": true, "RemoveRouting": true, "AlterRouting": true, "MoveRouting": true, "MoveRules": true, "SetRuleEnabled": true,
	"AddInbound": true, "RemoveInbound": true, "AlterInbound": true,
	"AddOutbound": true, "RemoveOutbound": true, "AlterOutbound": true,
	"UpdateSubscription": true, "AddSubscription": true, "RemoveSubscription": true, "AlterSubscription": true, "SelectConfig": true,
	"StartUpdate": true, "PauseUpdate": true, "ResumeUpdate": true, "StopUpdate": true,
	"ApplySetup": true,
}

// eventState is what an event says about the daemon besides its own properties.
type eventState struct {
	state   store.State
	running bool
}

// stateForEvent is the state now. A change that is being applied holds s.mu for as long as
// Xray takes, and no answer may wait for that only to be counted: an event meanwhile
// describes the state of the last one.
func (s *Server) stateForEvent() eventState {
	if s.mu.TryLock() {
		defer s.mu.Unlock()
		now := eventState{s.state, s.xray.Running()}
		s.lastEvent.Store(&now)
		return now
	}
	if last := s.lastEvent.Load(); last != nil {
		return *last
	}
	return eventState{state: store.State{Settings: store.DefaultSettings()}}
}

// trackLocked records an event while s.mu is held. It only reads st and immutable
// server fields, and analytics never takes s.mu itself.
func (s *Server) trackLocked(st store.State, event string, props map[string]any) {
	if s.analytics != nil {
		s.trackWith(eventState{st, s.xray.Running()}, event, props)
	}
}

func (s *Server) trackWith(st eventState, event string, props map[string]any) {
	if event == "analytics_disabled" {
		// An explicit opt-out must not queue telemetry after the person opted out.
		return
	}
	s.analytics.Track(event, s.withCommonProps(st, props))
}

func (s *Server) withCommonProps(st eventState, props map[string]any) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	for k, v := range s.commonProps(st) {
		if _, ok := props[k]; !ok {
			props[k] = v
		}
	}
	return props
}

// track is the unlocked variant. It never waits for s.mu.
func (s *Server) track(event string, props map[string]any) {
	if s.analytics != nil {
		s.trackWith(s.stateForEvent(), event, props)
	}
}

// trackAt records a client event with its original timestamp.
func (s *Server) trackAt(event string, props map[string]any, ts time.Time) {
	if s.analytics == nil || event == "analytics_disabled" {
		return
	}
	s.analytics.TrackAt(event, s.withCommonProps(s.stateForEvent(), props), ts)
}

func (s *Server) trackError(event string, err error, props map[string]any, unexpected bool) {
	if err == nil || s.analytics == nil {
		return
	}
	s.trackErrorWith(s.stateForEvent(), event, err, props, unexpected)
}

func (s *Server) trackErrorLocked(st store.State, event string, err error, props map[string]any, unexpected bool) {
	if err == nil || s.analytics == nil {
		return
	}
	s.trackErrorWith(eventState{st, s.xray.Running()}, event, err, props, unexpected)
}

func (s *Server) trackErrorWith(st eventState, event string, err error, props map[string]any, unexpected bool) {
	base := s.commonProps(st)
	for k, v := range props {
		base[k] = v
	}
	s.analytics.TrackErrorWithOptions(event, err, base, analytics.ErrorOptions{UnexpectedMessage: unexpected, Exception: unexpected})
}

// expectedApplyError classifies operational apply failures (port, transport and TUN
// conditions) that callers report as expected events without an exception/message.
func expectedApplyError(err error) bool {
	switch analytics.ErrorKind(err) {
	case "port_in_use", "tun_route_conflict", "tun_driver", "permission_denied",
		"timeout", "connection_refused", "dns", "cancelled", "precondition",
		"invalid", "xray_config", "read_only", "disk_full", "file_busy":
		return true
	}
	return false
}

// applyAnalyticsSetting applies a settings analytics change in the required order:
// opt-out disables and purges first and never emits an analytics_disabled event;
// opt-in enables and then records analytics_enabled.
func (s *Server) applyAnalyticsSetting(on bool) {
	if s.analytics == nil {
		return
	}
	if !on {
		s.analytics.SetEnabled(false)
		return
	}
	s.analytics.SetEnabled(true)
	s.track("analytics_enabled", map[string]any{"source": "settings"})
}

// TrackPanic records a recovered panic with a scrubbed message and stack fingerprint.
// It avoids s.mu: a panic can happen while a handler holds it.
func (s *Server) TrackPanic(value any, stack []byte) {
	if s.analytics == nil {
		return
	}
	err := fmt.Errorf("panic: %v", value)
	s.analytics.TrackError("daemon_panic", err, map[string]any{
		"app_version":       Version,
		"stack_fingerprint": coreanalytics.StackFingerprint(stack),
	}, true)
}

// RecordPanic leaves everything there is to know about a panic in method where it outlives
// the daemon: its log, its diagnostics and the analytics outbox, sent now if a server is
// connected. Like TrackPanic it avoids s.mu, which the handler that panicked may still hold.
func (s *Server) RecordPanic(ctx context.Context, method string, value any, stack []byte) {
	log.Printf("panic in %s: %v\n%s", method, value, stack)
	s.diagnostic(ctx, "error", "Panic in "+method, fmt.Errorf("%v", value))
	s.TrackPanic(value, stack)
	if s.analytics != nil {
		s.analytics.FlushAndClose()
	}
}

func (s *Server) commonProps(now eventState) map[string]any {
	st := now.state
	set := st.Settings
	role := "user"
	if s.id.Privileged {
		role = "privileged"
	}
	return map[string]any{
		"app_version":        Version,
		"xray_version":       s.xray.GetVersion(),
		"xray_running":       now.running,
		"arch":               runtime.GOARCH,
		"daemon_role":        role,
		"privileged":         s.id.Privileged,
		"service_installed":  service.Installed(),
		"tun_enabled":        set.Tun,
		"rule_count":         len(st.Rules),
		"inbound_count":      len(st.Inbounds),
		"outbound_count":     len(st.Outbounds),
		"subscription_count": s.subCount.Load(),
		"total_config_count": s.totalConfigs.Load(),
	}
}

func (s *Server) analyticsLoop(ctx context.Context) {
	if s.analytics == nil {
		return
	}
	s.analytics.DrainOutbox(ctx)
	s.analytics.DrainSpool(ctx)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	var lastFailures, lastDrops uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.flushConnectivity()
			failures, drops := s.analytics.DeliveryStats()
			if failures != lastFailures || drops != lastDrops {
				s.Log("warning", fmt.Sprintf("analytics delivery: %d failed sends, %d dropped queued events", failures, drops))
				lastFailures, lastDrops = failures, drops
			}
			s.analytics.DrainOutbox(ctx)
			s.analytics.DrainSpool(ctx)
		}
	}
}

// CloseAnalytics flushes queued events. Safe to call more than once.
func (s *Server) CloseAnalytics() {
	if s.analytics != nil {
		s.flushConnectivity()
		s.analytics.FlushAndClose()
	}
}

// TrackDaemonError records a daemon-level failure that isn't tied to one RPC. These
// are unexpected, so they include the scrubbed message.
func (s *Server) TrackDaemonError(where string, err error) {
	s.trackError("daemon_error", err, map[string]any{"where": where}, true)
}

// TrackDaemonStopped records the end of the process once.
func (s *Server) TrackDaemonStopped(reason string) {
	s.stopTracked.Do(func() {
		s.track("daemon_stopped", map[string]any{
			"reason":         reason,
			"uptime_seconds": int64(time.Since(s.startedAt).Seconds()),
		})
	})
}

// CaptureEvent accepts one CLI event. Invalid or oversized events are ignored rather
// than failing the CLI.
func (s *Server) CaptureEvent(_ context.Context, req *pb.CaptureEventRequest) (*pb.CaptureEventResponse, error) {
	if s.analytics == nil || !s.analytics.Enabled() {
		return &pb.CaptureEventResponse{}, nil
	}
	if !analytics.ClientEventAllowed(req.Event) {
		return nil, status.Error(codes.InvalidArgument, "event not allowed")
	}
	if len(req.PropertiesJson) > 16<<10 {
		return nil, status.Error(codes.InvalidArgument, "properties too large")
	}
	props := map[string]any{}
	if req.PropertiesJson != "" {
		if err := json.Unmarshal([]byte(req.PropertiesJson), &props); err != nil || props == nil {
			return nil, status.Error(codes.InvalidArgument, "properties must be a JSON object")
		}
	}
	analytics.CleanClientProps(props)
	props["source"] = "cli"
	ts := time.Now()
	if req.TimestampMs > 0 {
		ts = time.UnixMilli(req.TimestampMs)
	}
	if time.Since(ts) > 7*24*time.Hour || time.Until(ts) > time.Minute {
		return &pb.CaptureEventResponse{}, nil
	}
	s.trackAt(req.Event, props, ts)
	s.analytics.TrackClientException(req.Event, props, ts)
	return &pb.CaptureEventResponse{}, nil
}

// UnaryInterceptor reports failures of user-facing RPCs. Reads and streams are skipped.
func (s *Server) UnaryInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		method := strings.TrimPrefix(info.FullMethod, rpcMethodPrefix)
		if ignoredRPCs[method] {
			return handler(ctx, req)
		}
		source := "rpc"
		if md, ok := metadata.FromIncomingContext(ctx); ok {
			switch v := md.Get("masir-client"); {
			case len(v) == 1 && (v[0] == "gui" || v[0] == "cli"):
				source = v[0]
			}
		}
		op := coreanalytics.NewOperation(method, source)
		ctx = context.WithValue(ctx, operationKey{}, op)
		if !measuredRPCs[method] {
			ctx = context.WithValue(ctx, unreportedKey{}, true)
			resp, err := handler(ctx, req)
			if err != nil && status.Code(err) != codes.Canceled {
				s.diagnostic(ctx, "error", method, err)
				s.trackError("rpc_failed", err, map[string]any{"method": method}, false)
			}
			return resp, err
		}
		s.track("operation_started", op.Props(""))
		resp, err := handler(ctx, req)
		outcome := "success"
		if err != nil {
			outcome = "failure"
			if status.Code(err) != codes.Canceled {
				s.diagnostic(ctx, "error", method, err)
			}
		}
		if status.Code(err) == codes.Canceled {
			outcome = "cancelled"
		}
		props := op.Props(outcome)
		props["method"] = method
		if err != nil && outcome != "cancelled" {
			s.trackError("operation_finished", err, props, false)
			s.trackError("rpc_failed", err, props, false)
		} else {
			s.track("operation_finished", props)
		}
		// Count operation_finished for outcomes; legacy rpc_failed and subsystem
		// diagnostics share its ID and must not be counted as additional failures.
		return resp, err
	}

}

func matcherKinds(raw string) []string {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &m) != nil {
		return nil
	}
	known := []string{"process", "domain", "ip", "port", "network", "protocol", "source", "sourcePort"}
	var out []string
	for _, k := range known {
		if _, ok := m[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

func targetKind(raw string) string {
	switch {
	case raw == "direct", raw == "block", raw == "proxy":
		return raw
	case strings.HasPrefix(raw, "config:"):
		return "config"
	case strings.HasPrefix(raw, "outbound:"):
		return "outbound"
	}
	return "unknown"
}

func (s *Server) refreshSubscriptionCounts() {
	if s.subs == nil {
		return
	}
	all, err := s.subs.List()
	if err != nil {
		return
	}
	configs, subscriptions := 0, 0
	for i := range all {
		configs += len(all[i].Configs)
		if !all[i].Local() {
			subscriptions++
		}
	}
	s.subCount.Store(int64(subscriptions))
	s.totalConfigs.Store(int64(configs))
}

type operationKey struct{}

// unreportedKey marks a request whose operation sends no events of its own: it still
// names the request in diagnostics, but nothing may call it a parent.
type unreportedKey struct{}

func operationProps(ctx context.Context, props map[string]any) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	if op, ok := ctx.Value(operationKey{}).(coreanalytics.Operation); ok {
		for k, v := range op.Props("") {
			props[k] = v
		}
	}
	return props
}
