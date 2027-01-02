package server

import (
	"context"
	"errors"
	"fmt"
	"time"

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
const linkTimeout = 15 * time.Second

func (s *Server) ImportLocalConfigs(ctx context.Context, req *pb.ImportLocalConfigsRequest) (*pb.ImportLocalConfigsResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, linkTimeout)
	defer cancel()
	parsed, skipped, err := subs.ParseLocal(ctx, []byte(req.Text))
	if err != nil {
		return nil, toStatus(err)
	}
	configs := parsed[:0]
	var refused error
	for _, c := range parsed {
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

func (s *Server) AlterLocalConfig(ctx context.Context, req *pb.AlterLocalConfigRequest) (*pb.AlterLocalConfigResponse, error) {
	var raw []byte
	if req.Json != nil {
		raw = []byte(*req.Json)
	}
	c, err := s.alterConfig(ctx, subs.LocalID, req.ConfigId, req.Name, raw, req.ExpectedContentId)
	if err != nil {
		return nil, err
	}
	return &pb.AlterLocalConfigResponse{Config: c}, nil
}

func (s *Server) AlterConfig(ctx context.Context, req *pb.AlterConfigRequest) (*pb.AlterConfigResponse, error) {
	c, err := s.alterConfig(ctx, req.SubscriptionId, req.ConfigId, nil, []byte(req.Json), req.ExpectedContentId)
	if err != nil {
		return nil, err
	}
	return &pb.AlterConfigResponse{Config: c}, nil
}

// alterConfig saves an edited server and, when it is in use, runs it. If Xray can't run it,
// the previous version is put back and keeps running.
func (s *Server) alterConfig(ctx context.Context, subID, configID string, name *string, raw []byte, expectedContentID string) (*pb.SubscriptionConfig, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	prev, next, err := s.subs.Edit(subID, configID, name, raw, expectedContentID)
	if err != nil {
		return nil, toStatus(err)
	}
	apply := false
	if prev.ContentID() != next.ContentID() {
		if err := s.checkLocalConfig(next); err != nil {
			return nil, err
		}
		if apply, err = s.configInUse(subID, configID); err != nil {
			return nil, toStatus(err)
		}
	}
	if prev.Edited() && !next.Edited() && !apply { // the provider's version gets this one's id
		if apply, err = s.configInUse(subID, prev.EditedFrom); err != nil {
			return nil, toStatus(err)
		}
	}
	if apply {
		s.collectTrafficLocked(ctx)
	}
	if err := s.subs.Replace(subID, prev, next); err != nil {
		return nil, toStatus(err)
	}
	if apply {
		if err := s.applyLockedWithCollection(ctx, s.state, true, false); err != nil {
			// One that is gone by now has nothing to be put back.
			if rerr := s.subs.Replace(subID, next, prev); rerr != nil && !errors.Is(rerr, subs.ErrChanged) && !errors.Is(rerr, subs.ErrNotFound) {
				s.recordApplyFailureLocked(ctx, "Restore previous server", errors.Join(err, fmt.Errorf("restore server: %w", rerr)))
				return nil, err
			}
			if aerr := s.applyLocked(context.WithoutCancel(ctx), s.state, false); aerr != nil {
				s.recordApplyFailureLocked(ctx, "Restore previous configuration", aerr)
			}
			return nil, err
		}
	} else {
		s.changes.notify() // other clients list the server, and status carries the selected one's name
	}
	s.Log("info", "server changed: "+next.Name)
	s.refreshSubscriptionCounts() // an edit can add one, or end
	return s.toPBConfig(subID, &next), nil
}

// configInUse reports whether what runs depends on a server: the selection, or a rule pinned
// to it, or to one it stands in for. Expects s.mu held.
func (s *Server) configInUse(subID, id string) (bool, error) {
	a, err := s.subs.Active()
	if err != nil {
		return false, err
	}
	if a.SubscriptionID == subID && a.ConfigID == id {
		return true, nil
	}
	for _, r := range s.state.Rules {
		if r.Target.Kind != store.TargetConfig || r.Target.SubscriptionID != subID {
			continue
		}
		if c, ok := s.resolveTarget(r.Target); ok && c.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) RemoveLocalConfig(ctx context.Context, req *pb.RemoveLocalConfigRequest) (*pb.RemoveLocalConfigResponse, error) {
	if err := s.removeConfig(ctx, subs.LocalID, req.ConfigId); err != nil {
		return nil, err
	}
	return &pb.RemoveLocalConfigResponse{}, nil
}

func (s *Server) RemoveConfig(ctx context.Context, req *pb.RemoveConfigRequest) (*pb.RemoveConfigResponse, error) {
	if err := s.removeConfig(ctx, req.SubscriptionId, req.ConfigId); err != nil {
		return nil, err
	}
	return &pb.RemoveConfigResponse{}, nil
}

func (s *Server) removeConfig(ctx context.Context, subID, configID string) error {
	c, err := s.subs.RemoveConfig(ctx, subID, configID)
	if err != nil {
		return toStatus(err)
	}
	s.Log("info", "server deleted: "+c.Name)
	s.refreshSubscriptionCounts()
	return nil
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
