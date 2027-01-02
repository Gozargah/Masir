package server

import (
	"context"
	"slices"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// probeBudget is all the time one check gets, so that its answer is there before the client,
// which waits limits.Action, gives up. Two requests of a probe fit in it.
var probeBudget = limits.Action - limits.Grace

func (s *Server) TestLatency(ctx context.Context, req *pb.TestLatencyRequest) (*pb.TestLatencyResponse, error) {
	ctx, cancel := s.stoppingContext(ctx) // also cancelled by shutdown
	defer cancel()
	probeID := uint64(0)
	if id := req.TestId; id != "" {
		s.testMu.Lock()
		if _, exists := s.tests[id]; exists {
			s.testMu.Unlock()
			return nil, status.Error(codes.AlreadyExists, "test id already running")
		}
		if s.probes == nil {
			s.probes = map[uint64]context.CancelFunc{}
		}
		s.nextProbe++
		probeID = s.nextProbe
		s.probes[probeID] = cancel
		s.tests[id] = cancel
		s.testMu.Unlock()
		defer func() {
			s.testMu.Lock()
			delete(s.tests, id)
			delete(s.probes, probeID)
			s.testMu.Unlock()
		}()
	} else {
		s.testMu.Lock()
		if s.probes == nil {
			s.probes = map[uint64]context.CancelFunc{}
		}
		s.nextProbe++
		probeID = s.nextProbe
		s.probes[probeID] = cancel
		s.testMu.Unlock()
		defer func() {
			s.testMu.Lock()
			delete(s.probes, probeID)
			s.testMu.Unlock()
		}()
	}

	started := time.Now()
	probing, stop := context.WithTimeout(ctx, probeBudget)
	defer stop()
	d, err := xray.MeasureDelay(probing, []byte(req.XrayConfigJson), xray.LatencyOptions{URL: req.ProbeUrl, CurrentTunName: s.probeTunName, DNSServers: s.probeDNS()})

	if ctx.Err() != nil { // cancelled or timed out: this is an RPC-level outcome
		return nil, status.FromContextError(ctx.Err()).Err()
	}
	s.recordConnectivity(time.Since(started), err)
	if err != nil { // the proxy just doesn't work: a normal answer, not an RPC failure
		return &pb.TestLatencyResponse{Error: err.Error()}, nil
	}
	return &pb.TestLatencyResponse{LatencyMs: d.Milliseconds()}, nil
}

// cancelLatencyTests cancels every in-flight latency probe, named or unnamed.
func (s *Server) cancelLatencyTests() {
	s.testMu.Lock()
	for _, cancel := range s.tests {
		cancel()
	}
	for _, cancel := range s.probes {
		cancel()
	}
	s.testMu.Unlock()
}

func (s *Server) CancelLatencyTest(ctx context.Context, req *pb.CancelLatencyTestRequest) (*pb.CancelLatencyTestResponse, error) {
	s.testMu.Lock()
	cancel, ok := s.tests[req.TestId]
	s.testMu.Unlock()
	if !ok {
		return nil, status.Error(codes.NotFound, "no such test")
	}
	cancel() // the running handler sees ctx.Err() and returns Canceled
	return &pb.CancelLatencyTestResponse{}, nil
}

func (s *Server) probeTunName() string {
	s.mu.Lock()
	running := s.running
	s.mu.Unlock()
	if running.tun && running.tunName == "" {
		return s.xray.TunName() // Xray picked it
	}
	return running.tunName
}

// probeDNS is what a probe asks for names while the TUN has the system's resolver.
func (s *Server) probeDNS() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.state.Settings.DNSServers)
}
