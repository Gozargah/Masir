package main

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// failingTestStream reports one result, then ends with err.
type failingTestStream struct {
	grpc.ClientStream
	sent bool
	err  error
}

func (s *failingTestStream) Recv() (*pb.TestSubscriptionLatencyResponse, error) {
	if !s.sent {
		s.sent = true
		return &pb.TestSubscriptionLatencyResponse{ConfigId: "cfg1", Result: &pb.LatencyResult{LatencyMs: 42}}, nil
	}
	return nil, s.err
}

func (f *jsonCommandDaemon) TestSubscriptionLatency(_ context.Context, in *pb.TestSubscriptionLatencyRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[pb.TestSubscriptionLatencyResponse], error) {
	if err := f.testErrs[in.SubscriptionId]; err != nil {
		return &failingTestStream{err: err}, nil
	}
	return &failingTestStream{err: io.EOF}, nil
}

func TestSubTestJSONSaysWhyItFailed(t *testing.T) {
	configs := []*pb.SubscriptionConfig{{Id: "cfg1", Name: "Germany"}}
	f := &jsonCommandDaemon{
		subs: []*pb.Subscription{{Id: "s1", Name: "Home", Configs: configs}, {Id: "s2", Name: "Work", Configs: configs}, {Id: "s3", Name: "Zoo", Configs: configs}},
		testErrs: map[string]error{
			"s2": status.Error(codes.Internal, "save latency: no space left on device"),
			"s3": status.Error(codes.Internal, "another failure"),
		},
	}
	out, diagnostic, code := runJSONCommand(t, f, "sub", "test", "--json")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 3 {
		t.Errorf("stdout = %q (%v), want the three results", out, err)
	}
	var failed struct{ Code, Error string }
	if err := json.Unmarshal([]byte(diagnostic), &failed); err != nil {
		t.Fatalf("stderr isn't one JSON object: %q", diagnostic)
	}
	if code != 1 || !strings.Contains(failed.Error, "Work") || !strings.Contains(failed.Error, "no space left on device") {
		t.Errorf("exit %d, error = %q, want the first subscription that failed and why", code, failed.Error)
	}
}
