package server

import (
	"context"
	"fmt"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/steps"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (s *Server) GetSettings(ctx context.Context, _ *pb.GetSettingsRequest) (*pb.GetSettingsResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return &pb.GetSettingsResponse{Settings: toPBSettings(s.state.Settings), Defaults: toPBSettings(store.DefaultSettings())}, nil
}

func (s *Server) UpdateSettings(ctx context.Context, req *pb.UpdateSettingsRequest) (*pb.UpdateSettingsResponse, error) {
	var out store.Settings
	hop, turnedOff, comesOn := store.ExitHop(""), 0, false
	if req.ExitHop != nil {
		var err error
		if hop, err = pbToStoreExitHop(*req.ExitHop); err != nil {
			return nil, err
		}
		if hop == store.ExitHopWARP {
			s.mu.Lock()
			turnedOff = s.exit.turnedOff
			s.mu.Unlock()
			// Before the change, which holds the lock that everything else waits for.
			if err := s.prepareExit(ctx); err != nil {
				return nil, toStatus(err)
			}
		}
	}
	turnOn := req.AlwaysOnProxy != nil && *req.AlwaysOnProxy
	wasIdle := false
	err := s.changeWith(ctx, "settings updated", func(st *store.State) error {
		set := &st.Settings
		if req.AlwaysOnProxy != nil {
			set.AlwaysOnProxy = *req.AlwaysOnProxy
		}
		if req.AllowLan != nil {
			set.AllowLAN = *req.AllowLan
		}
		if req.ProxyPort != nil {
			set.ProxyPort = int(*req.ProxyPort)
		}
		if req.DohDns != nil {
			set.DoHDNS = *req.DohDns
		}
		if req.DnsServers != nil {
			set.DNSServers = req.DnsServers.Values
		}
		if req.TunDns != nil {
			set.TunDNS = req.TunDns.Values
		}
		if req.TunGateway != nil {
			set.TunGateway = *req.TunGateway
		}
		if req.SubIntervalMinutes != nil {
			set.SubIntervalMinutes = int(*req.SubIntervalMinutes)
		}
		if req.XrayLogLevel != nil {
			set.XrayLogLevel = store.NormalizeXrayLogLevel(*req.XrayLogLevel)
		}
		if req.Analytics != nil {
			set.Analytics = *req.Analytics
		}
		if req.RulesEnabled != nil {
			set.RulesEnabled = *req.RulesEnabled
		}
		if req.UpdateChannel != nil {
			ch, err := pbToStoreChannel(*req.UpdateChannel)
			if err != nil {
				return err
			}
			set.UpdateChannel = ch
		}
		if hop != "" {
			// Taken back while it waited: what came after it may be saved already.
			if err := ctx.Err(); err != nil {
				return err
			}
			if hop == store.ExitHopWARP {
				if s.exit.turnedOff != turnedOff {
					return status.Error(codes.Aborted, "the exit hop was turned off while the WARP device was being registered")
				}
				if err := s.exitServerLocked(); err != nil {
					return err
				}
				comesOn = set.ExitHop != hop
			}
			set.ExitHop = hop
		}
		out = *set
		return set.Validate()
	}, changeHooks{
		begin: func() {
			// Switching always-on proxy on means "proxy now", idle or not. The swap
			// is serialized with the change and apply under s.mu.
			if turnOn {
				wasIdle = s.idle.Swap(false)
			}
		},
		abort: func() {
			if wasIdle {
				wasIdle = false
				s.idle.Store(true)
			}
		},
		commit: func(st store.State) {
			if hop != "" {
				s.exit.registerErr = ""
			}
			if hop == store.ExitHopNone {
				s.exit.turnedOff++
			}
			if comesOn && s.exit.comesOn != nil {
				s.exit.tellComesOn()
				s.exit.comesOn, s.exit.tellComesOn = nil, nil
			}
			// Side effects run under the same lock as the saved state transition so
			// two concurrent requests cannot apply them in the opposite order.
			if req.Analytics != nil && s.analytics != nil {
				if *req.Analytics {
					s.analytics.SetEnabled(true)
					s.trackLocked(st, "analytics_enabled", map[string]any{"source": "settings"})
				} else {
					// Opt-out disables the client before tracking: analytics_disabled
					// must not be queued through the client being closed.
					s.analytics.SetEnabled(false)
					s.trackLocked(st, "analytics_disabled", map[string]any{"source": "settings"})
				}
			}
			if s.subs != nil {
				s.subs.SetInterval(time.Duration(st.Settings.SubIntervalMinutes) * time.Minute)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	return &pb.UpdateSettingsResponse{Settings: toPBSettings(out)}, nil
}

func (s *Server) SetPower(ctx context.Context, req *pb.SetPowerRequest) (*pb.SetPowerResponse, error) {
	msg := "masir turned off"
	if req.On {
		msg = "masir turned on"
	}
	wasIdle := false
	start := time.Now()
	ctx, took := steps.With(ctx)
	err := s.changeWith(ctx, "", func(st *store.State) error {
		st.Settings.Power = req.On
		return nil
	}, changeHooks{
		begin: func() {
			if req.On {
				wasIdle = s.idle.Swap(false) // turning masir on ends idle
			}
		},
		abort: func() {
			if wasIdle {
				wasIdle = false
				s.idle.Store(true)
			}
		},
		commit: func(st store.State) {
			s.trackLocked(st, "power_changed", map[string]any{
				"on":  req.On,
				"tun": st.Settings.Tun,
			})
		},
	})
	if err != nil {
		s.trackError("power_changed_failed", err, map[string]any{"on": req.On}, false)
		return nil, err
	}
	// The person waited this long; a slow one is a report about one step of it.
	msg = fmt.Sprintf("%s in %d ms", msg, time.Since(start).Milliseconds())
	if detail := took.String(); detail != "" {
		msg += " (" + detail + ")"
	}
	s.Log("info", msg)
	return &pb.SetPowerResponse{}, nil
}

func (s *Server) SetFallback(ctx context.Context, req *pb.SetFallbackRequest) (*pb.SetFallbackResponse, error) {
	var f store.Fallback
	switch req.Fallback {
	case pb.Fallback_FALLBACK_DIRECT:
		f = store.FallbackDirect
	case pb.Fallback_FALLBACK_PROXY:
		f = store.FallbackProxy
	default:
		return nil, status.Error(codes.InvalidArgument, "fallback is required")
	}
	err := s.change(ctx, "fallback set to "+string(f), func(st *store.State) error {
		if f == store.FallbackProxy {
			active, err := s.subs.Active()
			if err != nil {
				return err
			}
			if len(active.Outbound) == 0 {
				return status.Error(codes.FailedPrecondition, "select a config before using the proxy fallback")
			}
		}
		st.Settings.Fallback = f
		return nil
	})
	if err != nil {
		s.trackError("routing_mode_changed_failed", err, nil, false)
		return nil, err
	}
	return &pb.SetFallbackResponse{}, nil
}

// SetTunEnabled refuses to turn TUN on without root, and saves nothing then,
// so the UI can elevate the daemon and call again.
func (s *Server) SetTunEnabled(ctx context.Context, req *pb.SetTunEnabledRequest) (*pb.SetTunEnabledResponse, error) {
	if req.Enabled && !s.id.Privileged {
		err := rootRequired()
		s.trackError("tun_failed", err, map[string]any{"enabled": true}, false)
		return nil, err
	}
	// Every connect asks for the tunnel before it turns power on. When it is saved already
	// and what runs matches, composing and applying the same config again only makes the
	// person wait.
	s.mu.Lock()
	same := s.state.Settings.Tun == req.Enabled && s.lastErr == "" &&
		s.xray.Running() == (s.state.Settings.XrayRuns() && !s.idle.Load())
	s.mu.Unlock()
	if same {
		return &pb.SetTunEnabledResponse{}, nil
	}
	prevTun := false
	err := s.changeWith(ctx, fmt.Sprintf("tun enabled: %v", req.Enabled), func(st *store.State) error {
		st.Settings.Tun = req.Enabled
		return nil
	}, changeHooks{
		begin: func() { prevTun = s.state.Settings.Tun },
		commit: func(st store.State) {
			if prevTun != req.Enabled {
				s.trackLocked(st, "tun_changed", map[string]any{"enabled": req.Enabled})
			}
		},
	})
	if err != nil {
		s.trackError("tun_failed", err, map[string]any{"enabled": req.Enabled}, false)
		return nil, err
	}
	return &pb.SetTunEnabledResponse{}, nil
}

func rootRequired() error {
	st := status.New(codes.FailedPrecondition, "tun mode needs the daemon to run as root")
	if d, err := st.WithDetails(&errdetails.ErrorInfo{Domain: "masir", Reason: "ROOT_REQUIRED"}); err == nil {
		st = d
	}
	return st.Err()
}

func toPBSettings(s store.Settings) *pb.Settings {
	f := pb.Fallback_FALLBACK_DIRECT
	if s.Fallback == store.FallbackProxy {
		f = pb.Fallback_FALLBACK_PROXY
	}
	return &pb.Settings{
		Power:         s.Power,
		Tun:           s.Tun,
		AlwaysOnProxy: s.AlwaysOnProxy,
		Fallback:      f,
		AllowLan:      s.AllowLAN,
		ProxyPort:     uint32(s.ProxyPort),
		DohDns:        s.DoHDNS,
		DnsServers:    s.DNSServers,
		TunDns:        s.TunDNS,
		TunGateway:    s.TunGateway,

		SubIntervalMinutes: uint32(s.SubIntervalMinutes),
		XrayLogLevel:       s.XrayLogLevel,
		Analytics:          s.Analytics,
		RulesEnabled:       s.RulesEnabled,
		UpdateChannel:      storeToPBChannel(s.UpdateChannel),
		ExitHop:            storeToPBExitHop(s.ExitHop),
	}
}

func storeToPBExitHop(hop store.ExitHop) pb.ExitHop {
	if hop == store.ExitHopWARP {
		return pb.ExitHop_EXIT_HOP_WARP
	}
	return pb.ExitHop_EXIT_HOP_NONE
}

func pbToStoreExitHop(hop pb.ExitHop) (store.ExitHop, error) {
	switch hop {
	case pb.ExitHop_EXIT_HOP_NONE:
		return store.ExitHopNone, nil
	case pb.ExitHop_EXIT_HOP_WARP:
		return store.ExitHopWARP, nil
	}
	return "", status.Error(codes.InvalidArgument, "exit hop must be none or warp")
}

func storeToPBChannel(ch store.UpdateChannel) pb.UpdateChannel {
	if ch == store.UpdateChannelBeta {
		return pb.UpdateChannel_UPDATE_CHANNEL_BETA
	}
	return pb.UpdateChannel_UPDATE_CHANNEL_STABLE
}

func pbToStoreChannel(ch pb.UpdateChannel) (store.UpdateChannel, error) {
	switch ch {
	case pb.UpdateChannel_UPDATE_CHANNEL_STABLE:
		return store.UpdateChannelStable, nil
	case pb.UpdateChannel_UPDATE_CHANNEL_BETA:
		return store.UpdateChannelBeta, nil
	}
	return "", status.Error(codes.InvalidArgument, "update channel must be stable or beta")
}
