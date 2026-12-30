package server

import (
	"context"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/store"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

const (
	defaultTrafficInterval = time.Second
	minTrafficInterval     = 250 * time.Millisecond
)

func (s *Server) WatchTraffic(req *pb.WatchTrafficRequest, stream pb.DaemonService_WatchTrafficServer) error {
	every := time.Duration(req.IntervalMs) * time.Millisecond
	if every == 0 {
		every = defaultTrafficInterval
	}
	every = max(every, minTrafficInterval)

	// A rate needs two readings. Take the first at once and the second soon after, so that
	// whoever starts to watch isn't left without a speed for the interval.
	tick := time.NewTicker(minTrafficInterval)
	defer tick.Stop()
	var (
		prev     TrafficReading
		prevTime time.Time
		told     bool // the watcher has a speed since Xray came up
	)
	for n := 0; ; n++ {
		cur, ok := s.collectTrafficWithInbound(stream.Context())
		now := time.Now() // the tick can be older than the reading, which waits for locks
		var res *pb.WatchTrafficResponse
		if ok {
			res = rate(prev, prevTime, cur, now)
		} else if told { // or that speed would stand for as long as Xray is down
			res = &pb.WatchTrafficResponse{}
		}
		if res != nil && stream.Context().Err() == nil {
			if err := stream.Send(res); err != nil {
				return err
			}
		}
		// While Xray is down cur isn't valid, so counting starts again once it is back.
		prev, prevTime = cur, now
		told = ok && (told || res != nil)

		if n == 1 {
			tick.Reset(every)
		}
		select {
		case <-stream.Context().Done():
			return nil
		case <-s.stopped:
			return nil
		case <-tick.C:
		}
	}
}

// collectTrafficWithInbound queries both inbound and outbound stats in a single
// pass over Xray's stats manager, updates cumulative attribution, and returns the
// current inbound reading.
func (s *Server) collectTrafficWithInbound(ctx context.Context) (TrafficReading, bool) {
	activeSub, activeCfg, tagToServer, locked := s.acquireTrafficSnapshot(ctx)
	if !locked {
		return TrafficReading{}, false
	}
	defer s.collectMu.Unlock()

	in, raw, gen, ok, err := s.xray.TrafficSnapshot(ctx)
	if err != nil {
		return TrafficReading{}, false
	}
	s.updateTraffic(raw, gen, ok, activeSub, activeCfg, tagToServer)
	s.forgetTraffic(raw, gen)
	if !ok {
		return TrafficReading{}, false
	}
	return TrafficReading{Up: in.Up, Down: in.Down, Valid: true}, true
}

func (s *Server) acquireTrafficSnapshot(ctx context.Context) (activeSub, activeCfg string, tagToServer map[string]string, ok bool) {
	// Do not hold mu while waiting for another query: status also needs mu.
	for {
		if ctx.Err() != nil {
			return "", "", nil, false
		}
		s.mu.Lock()
		if s.collectMu.TryLock() {
			break
		}
		s.mu.Unlock()
		s.collectMu.Lock()
		s.collectMu.Unlock()
	}
	activeSub, activeCfg, tagToServer = s.trafficAttributionLocked()
	s.mu.Unlock()
	return activeSub, activeCfg, tagToServer, true
}

// collectTraffic queries outbound stats from Xray and accumulates them into
// per-outbound and per-server counters that survive Xray restarts.
func (s *Server) collectTraffic(ctx context.Context) {
	activeSub, activeCfg, tagToServer, ok := s.acquireTrafficSnapshot(ctx)
	if !ok {
		return
	}
	defer s.collectMu.Unlock()

	s.collectTrafficReading(ctx, activeSub, activeCfg, tagToServer)
}

// collectTrafficLocked is called when s.mu is already held (e.g. during applyLocked).
func (s *Server) collectTrafficLocked(ctx context.Context) {
	s.collectMu.Lock()
	defer s.collectMu.Unlock()
	activeSub, activeCfg, tagToServer := s.trafficAttributionLocked()
	s.collectTrafficReading(ctx, activeSub, activeCfg, tagToServer)
}

// trafficAttributionLocked snapshots the selection and rules under s.mu.
func (s *Server) trafficAttributionLocked() (activeSub, activeCfg string, tagToServer map[string]string) {
	if s.subs != nil {
		if a, err := s.subs.Active(); err == nil {
			activeSub, activeCfg = a.SubscriptionID, a.ConfigID
		}
	}
	tagToServer = make(map[string]string)
	for _, rr := range s.resolved {
		if rr.OutboundTag == xray.ExitTag {
			continue // pinned to the selected server, whose own outbound counts it
		}
		if rr.Rule.Target.Kind == store.TargetConfig && rr.OutboundTag != "" && !rr.FellBack {
			tagToServer[rr.OutboundTag] = rr.Rule.Target.SubscriptionID + "/" + rr.Rule.Target.ConfigID
		}
	}

	return activeSub, activeCfg, tagToServer
}

// collectTrafficReading is called with collectMu held, so readings are applied in order.
func (s *Server) collectTrafficReading(ctx context.Context, activeSub, activeCfg string, tagToServer map[string]string) {
	if ctx.Err() != nil {
		return
	}
	raw, gen, ok, err := s.xray.OutboundTraffic(ctx)
	if err != nil {
		return
	}
	s.updateTraffic(raw, gen, ok, activeSub, activeCfg, tagToServer)
	s.forgetTraffic(raw, gen)
}

// forgetTraffic drops the outbounds that are gone for good, which would otherwise fill
// every status. Their bytes are in the totals per server already. Expects collectMu held,
// since the next reading must not see a counter that starts over beside its old value.
func (s *Server) forgetTraffic(raw map[string]xray.Traffic, gen uint64) {
	s.dropOutbounds(s.xray.ForgetCounters(gen, raw))
}

func (s *Server) dropOutbounds(tags []string) {
	s.trafficMu.Lock()
	defer s.trafficMu.Unlock()
	for _, tag := range tags {
		delete(s.lastXrayOutbound, tag)
		delete(s.cumulativeOutbound, tag)
		delete(s.outboundServer, tag)
	}
}

func (s *Server) updateTraffic(raw map[string]xray.Traffic, gen uint64, ok bool, activeSub, activeCfg string, tagToServer map[string]string) {
	s.trafficMu.Lock()
	defer s.trafficMu.Unlock()

	if !ok {
		// Xray is not running; reset last reading map so new start counts from zero.
		s.lastXrayOutbound = map[string]xray.Traffic{}
		return
	}

	isNewInstance := gen != s.lastXrayGen
	s.lastXrayGen = gen
	if isNewInstance {
		s.lastXrayOutbound = map[string]xray.Traffic{}
		// What the last instance still kept of an earlier profile ended with it.
		maps.DeleteFunc(s.cumulativeOutbound, func(tag string, _ xray.Traffic) bool {
			_, runs := raw[tag]
			return !runs && (strings.HasPrefix(tag, "masir-profile/") || strings.HasPrefix(tag, "sub-"))
		})
		maps.DeleteFunc(s.outboundServer, func(tag, _ string) bool {
			_, runs := raw[tag]
			return !runs
		})
	}
	// A connection can outlive the rule that pinned its server, and still counts for it.
	maps.Copy(s.outboundServer, tagToServer)

	for tag, cur := range raw {
		shown := tag
		if tag == xray.ExitProxyTag {
			shown = xray.ProxyTag // the same server
		}
		prev := s.lastXrayOutbound[tag]
		var deltaUp, deltaDown uint64
		if cur.Up >= prev.Up {
			deltaUp = cur.Up - prev.Up
		} else {
			deltaUp = cur.Up // Xray restarted and reset its internal counters
		}
		if cur.Down >= prev.Down {
			deltaDown = cur.Down - prev.Down
		} else {
			deltaDown = cur.Down
		}

		var serverKey string
		if profile, ok := strings.CutPrefix(tag, "masir-flow/masir-profile/"); ok {
			subID, config, _ := strings.Cut(profile, "/")
			configID, _, _ := strings.Cut(config, "/")
			if subID != "" && configID != "" {
				serverKey = subID + "/" + configID
			}
		} else {
			out := s.cumulativeOutbound[shown]
			out.Up += deltaUp
			out.Down += deltaDown
			s.cumulativeOutbound[shown] = out
			if shown == xray.ProxyTag {
				if activeSub != "" && activeCfg != "" {
					serverKey = activeSub + "/" + activeCfg
				}
			} else {
				serverKey = s.outboundServer[tag]
			}
		}

		if serverKey != "" {
			srv := s.cumulativeServer[serverKey]
			srv.Up += deltaUp
			srv.Down += deltaDown
			s.cumulativeServer[serverKey] = srv
		}

		s.lastXrayOutbound[tag] = cur
	}
}

func (s *Server) serverTraffic(subID, configID string) xray.Traffic {
	s.trafficMu.Lock()
	defer s.trafficMu.Unlock()
	return s.cumulativeServer[subID+"/"+configID]
}

// GetOutboundTraffic returns cumulative traffic bytes per outbound tag and per server.
func (s *Server) GetOutboundTraffic(ctx context.Context, _ *pb.GetOutboundTrafficRequest) (*pb.GetOutboundTrafficResponse, error) {
	s.collectTraffic(ctx)

	s.trafficMu.Lock()
	defer s.trafficMu.Unlock()

	outbounds := make([]*pb.OutboundTraffic, 0, len(s.cumulativeOutbound))
	for tag, tr := range s.cumulativeOutbound {
		outbounds = append(outbounds, &pb.OutboundTraffic{
			Tag:           tag,
			UplinkBytes:   tr.Up,
			DownlinkBytes: tr.Down,
		})
	}
	sort.Slice(outbounds, func(i, j int) bool { return outbounds[i].Tag < outbounds[j].Tag })

	servers := make([]*pb.ServerTraffic, 0, len(s.cumulativeServer))
	for key, tr := range s.cumulativeServer {
		if subID, cfgID, ok := strings.Cut(key, "/"); ok {
			servers = append(servers, &pb.ServerTraffic{
				SubscriptionId: subID,
				ConfigId:       cfgID,
				UploadBytes:    tr.Up,
				DownloadBytes:  tr.Down,
			})
		}
	}
	sort.Slice(servers, func(i, j int) bool {
		if servers[i].SubscriptionId == servers[j].SubscriptionId {
			return servers[i].ConfigId < servers[j].ConfigId
		}
		return servers[i].SubscriptionId < servers[j].SubscriptionId
	})

	return &pb.GetOutboundTrafficResponse{
		Outbounds: outbounds,
		Servers:   servers,
	}, nil
}

// TrafficReading is one read of the counters.
type TrafficReading struct {
	Up, Down uint64
	Valid    bool
}

// rate is the speed between two readings, or nil without an earlier one. A counter that
// went down means Xray restarted in between, so that interval counts from zero.
func rate(prev TrafficReading, prevTime time.Time, cur TrafficReading, now time.Time) *pb.WatchTrafficResponse {
	if !prev.Valid {
		return nil
	}
	secs := now.Sub(prevTime).Seconds()
	if secs <= 0 {
		return nil
	}
	delta := func(before, after uint64) uint64 {
		if after < before {
			before = 0
		}
		return uint64(float64(after-before) / secs)
	}
	return &pb.WatchTrafficResponse{
		UplinkBps:     delta(prev.Up, cur.Up),
		DownlinkBps:   delta(prev.Down, cur.Down),
		UplinkTotal:   cur.Up,
		DownlinkTotal: cur.Down,
	}
}
