package server

import (
	"context"
	"log"
	"path/filepath"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-core/diagnostics"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// diagnosticPath is fixed at boot, before accepting RPCs. Privileged services
// use the same protected directory as the Xray log, never a user's path.
func (s *Server) initDiagnostics() {
	if dir := s.logDir(); dir != "" {
		s.diagnosticPath = filepath.Join(dir, "masir-daemon.log")
		entries, err := diagnostics.Recent(s.diagnosticPath, 100)
		if err != nil {
			log.Print("read daemon diagnostics: ", diagnostics.Redact(err.Error()))
			return
		}
		for _, e := range entries {
			if e.Component == "daemon" {
				s.logs.publish(&pb.LogEntry{TimestampMs: e.Time.UnixMilli(), Level: e.Level, Message: e.Action + ": " + e.Detail})
			}
		}
	}
}

func (s *Server) diagnostic(ctx context.Context, level, action string, err error) {
	if err == nil {
		return
	}
	op, ok := ctx.Value(operationKey{}).(analytics.Operation)
	if !ok {
		op = analytics.NewOperation(action, "background")
	}
	e := diagnostics.Entry{Time: time.Now(), Component: "daemon", Level: level, Action: action, Detail: diagnostics.Detail(err), ID: op.ID, Source: op.Source, Duration: time.Since(op.Started).Milliseconds(), Version: Version}
	s.logAt(e.Time, level, action+": "+diagnostics.Redact(e.Detail))
	if s.diagnosticPath != "" {
		if writeErr := diagnostics.Append(s.diagnosticPath, e); writeErr != nil {
			log.Print("daemon diagnostics: ", diagnostics.Redact(writeErr.Error()))
		}
	}
}
