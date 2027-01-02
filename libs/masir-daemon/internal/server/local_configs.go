package server

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/libs/masir-core/failure"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/compose"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/subs"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// checkLocalConfig refuses a server that could never be applied. Saved, it would fail
// only once selected or pinned, and then block every other change with its error.
func (s *Server) checkLocalConfig(c subs.Config) error {
	return CheckLocalConfig(c, s.id.Privileged)
}

// CheckLocalConfig is that check without a daemon. privileged refuses what only a root
// daemon must: a server that names files on this machine.
func CheckLocalConfig(c subs.Config, privileged bool) error {
	state := store.State{Settings: store.DefaultSettings()}
	state.Settings.Fallback = store.FallbackProxy
	out, err := compose.Build(compose.Input{State: state, Active: c.Outbound, ActiveProfile: c.Profile})
	if err == nil && privileged {
		err = xray.CheckNoLocalFiles(out.Config)
	}
	if err == nil {
		_, err = xray.ParseProfile(out.Config)
	}
	if err != nil {
		return toStatus(fmt.Errorf("%v: %w", err, subs.ErrInvalid))
	}
	return nil
}

// linkTimeout bounds the conversion of share links, which runs on text from anywhere.
// A variable for tests.
var linkTimeout = limits.Links

// linkStatus is toStatus for a conversion that may have reached linkTimeout.
func linkStatus(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, failure.LinksUnread)
	}
	return toStatus(err)
}

func (s *Server) ImportLocalConfigs(ctx context.Context, req *pb.ImportLocalConfigsRequest) (*pb.ImportLocalConfigsResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, linkTimeout)
	defer cancel()
	parsed, skipped, err := subs.ParseLocal(ctx, []byte(req.Text))
	if err != nil {
		return nil, linkStatus(err)
	}
	configs := parsed[:0]
	var refused error
	for _, c := range parsed {
		if err := ctx.Err(); err != nil {
			return nil, linkStatus(err)
		}
		if err := s.checkLocalConfig(c); err != nil {
			if refused == nil {
				refused = err
			}
			skipped++
			continue
		}
		configs = append(configs, c)
	}
	if len(configs) == 0 {
		return nil, refused
	}
	if len(configs) == 1 && subs.CleanText(req.Name) != "" {
		configs[0].Name = subs.CleanText(req.Name)
	}
	if err := ctx.Err(); err != nil { // the client may have gone, and would call it a failure
		return nil, linkStatus(err)
	}
	added, err := s.subs.AddLocal(configs)
	if err != nil {
		return nil, toStatus(err)
	}
	s.Log("info", fmt.Sprintf("imported %d server(s)", len(added)))
	s.refreshSubscriptionCounts()
	out := &pb.ImportLocalConfigsResponse{SubscriptionId: subs.LocalID, Skipped: uint32(skipped)}
	for i := range added {
		out.Configs = append(out.Configs, s.toPBConfig(subs.LocalID, &added[i]))
	}
	return out, nil
}

func (s *Server) DuplicateConfig(_ context.Context, req *pb.DuplicateConfigRequest) (*pb.DuplicateConfigResponse, error) {
	c, err := s.subs.Duplicate(req.SubscriptionId, req.ConfigId, req.Name)
	if err != nil {
		return nil, toStatus(err)
	}
	if err := s.checkLocalConfig(c); err != nil {
		return nil, err
	}
	added, err := s.subs.AddLocal([]subs.Config{c})
	if err != nil {
		return nil, toStatus(err)
	}
	s.Log("info", "server duplicated: "+c.Name)
	s.refreshSubscriptionCounts()
	return &pb.DuplicateConfigResponse{SubscriptionId: subs.LocalID, Config: s.toPBConfig(subs.LocalID, &added[0])}, nil
}

// AlterLocalConfig saves an edited server and, when it is in use, runs it. If Xray can't
// run it, the previous version is put back and keeps running.
func (s *Server) AlterLocalConfig(ctx context.Context, req *pb.AlterLocalConfigRequest) (*pb.AlterLocalConfigResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var raw []byte
	if req.Json != nil {
		raw = []byte(*req.Json)
	}
	prev, next, err := s.subs.EditLocal(req.ConfigId, req.Name, raw, req.ExpectedContentId)
	if err != nil {
		return nil, toStatus(err)
	}
	apply := prev.ContentID() != next.ContentID()
	if apply {
		if err := s.checkLocalConfig(next); err != nil {
			return nil, err
		}
		if apply, err = s.localConfigInUse(req.ConfigId); err != nil {
			return nil, toStatus(err)
		}
	}
	if apply {
		s.collectTrafficLocked(ctx)
	}
	if err := s.subs.ReplaceLocal(next); err != nil {
		return nil, toStatus(err)
	}
	if apply {
		if err := s.applyLockedWithCollection(ctx, s.state, true, false); err != nil {
			if rerr := s.subs.ReplaceLocal(prev); rerr != nil {
				s.recordApplyFailureLocked(ctx, "Restore previous server", errors.Join(err, fmt.Errorf("restore server: %w", rerr)))
				return nil, err
			}
			if aerr := s.applyLocked(context.WithoutCancel(ctx), s.state, false); aerr != nil {
				s.recordApplyFailureLocked(ctx, "Restore previous configuration", aerr)
			}
			return nil, err
		}
	} else if prev.Name != next.Name {
		s.changes.notify() // status carries the selected server's name
	}
	s.Log("info", "server changed: "+next.Name)
	return &pb.AlterLocalConfigResponse{Config: s.toPBConfig(subs.LocalID, &next)}, nil
}

// localConfigInUse reports whether what runs depends on a local server: the selection,
// or a rule pinned to it. Expects s.mu held.
func (s *Server) localConfigInUse(id string) (bool, error) {
	a, err := s.subs.Active()
	if err != nil {
		return false, err
	}
	if a.SubscriptionID == subs.LocalID && a.ConfigID == id {
		return true, nil
	}
	for _, r := range s.state.Rules {
		if r.Target.Kind == store.TargetConfig && r.Target.SubscriptionID == subs.LocalID && r.Target.ConfigID == id {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) RemoveLocalConfig(ctx context.Context, req *pb.RemoveLocalConfigRequest) (*pb.RemoveLocalConfigResponse, error) {
	c, err := s.subs.RemoveLocal(ctx, req.ConfigId)
	if err != nil {
		return nil, toStatus(err)
	}
	s.Log("info", "server deleted: "+c.Name)
	s.refreshSubscriptionCounts()
	return &pb.RemoveLocalConfigResponse{}, nil
}

func (s *Server) GetConfigShareLink(ctx context.Context, req *pb.GetConfigShareLinkRequest) (*pb.GetConfigShareLinkResponse, error) {
	c, err := s.subs.Config(req.SubscriptionId, req.ConfigId)
	if err != nil {
		return nil, toStatus(err)
	}
	ctx, cancel := context.WithTimeout(ctx, linkTimeout)
	defer cancel()
	link, err := subs.ShareLink(ctx, c)
	if err != nil {
		return nil, toStatus(err)
	}
	return &pb.GetConfigShareLinkResponse{Link: link}, nil
}
