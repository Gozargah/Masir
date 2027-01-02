package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// SelectConfig makes the config the "proxy" outbound, keeping a copy of it.
func (s *Server) SelectConfig(ctx context.Context, req *pb.SelectConfigRequest) (*pb.SelectConfigResponse, error) {
	if err := s.lockForChange(ctx); err != nil {
		return nil, err
	}
	defer s.mu.Unlock()

	c, err := s.subs.Config(req.SubscriptionId, req.ConfigId)
	if err != nil {
		return nil, toStatus(err)
	}
	prev, damaged := s.subs.Active()
	next := c.Active(req.SubscriptionId)
	s.collectTrafficLocked(ctx)
	if damaged != nil {
		// Nothing can be applied until a selection can be read again, so choosing a
		// server is how a person repairs this.
		if err := s.subs.ReplaceDamagedActive(next); err != nil {
			return nil, toStatus(errors.Join(damaged, err))
		}
		s.Log("warn", "the saved selection couldn't be read and was kept as active.json.bad: "+damaged.Error())
	} else if err := s.subs.SetActive(next); err != nil {
		return nil, toStatus(err)
	}
	if err := s.applyLockedWithCollection(ctx, s.state, true, false); err != nil {
		if damaged != nil {
			// There is no selection to go back to, and going back to none would send the
			// proxy's traffic out directly. The new one stays, and the retry loop applies it.
			s.recordApplyFailureLocked(ctx, "Apply selection", err)
			return nil, err
		}
		if rerr := s.subs.SetActive(prev); rerr != nil {
			// The new selection is still on disk while the old one runs. Report
			// the divergence and let the retry loop reconcile to the saved state.
			s.recordApplyFailureLocked(ctx, "Restore previous selection", errors.Join(err, fmt.Errorf("restore selection: %w", rerr)))
			return nil, err
		}
		if aerr := s.applyLocked(context.WithoutCancel(ctx), s.state, false); aerr != nil {
			s.recordApplyFailureLocked(ctx, "Restore previous configuration", aerr)
		}
		return nil, err
	}
	s.Log("info", "proxy set to "+c.Name)
	reason := req.Reason
	if reason == "" {
		reason = "api"
	}
	s.trackLocked(s.state, "proxy_selected", map[string]any{"selection": reason})
	return &pb.SelectConfigResponse{}, nil
}

func (s *Server) GetActiveConfig(ctx context.Context, _ *pb.GetActiveConfigRequest) (*pb.GetActiveConfigResponse, error) {
	s.collectTraffic(ctx)
	a, err := s.subs.Active()
	if err != nil {
		return nil, toStatus(err)
	}
	out := &pb.GetActiveConfigResponse{SubscriptionId: a.SubscriptionID, ConfigId: a.ConfigID}
	if a.ConfigID != "" {
		if c, err := s.subs.Config(a.SubscriptionID, a.ConfigID); err == nil {
			out.Config = s.toPBConfig(a.SubscriptionID, &c)
		}
	}
	return out, nil
}

func unixMilli(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}
