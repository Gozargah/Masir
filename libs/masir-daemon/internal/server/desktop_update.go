package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/geopack"
	"github.com/Gozargah/Masir/libs/masir-core/updatebundle"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/update"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// desktopReceipt is one streamed message or receive error from the reader goroutine.
type desktopReceipt struct {
	msg *pb.ImportDesktopUpdateRequest
	err error
}

// desktopReceiver reads the stream in a goroutine so a stalled sender can be
// abandoned when shutdown or the request deadline arrives.
func (s *Server) desktopReceiver(stream grpc.ClientStreamingServer[pb.ImportDesktopUpdateRequest, pb.ImportDesktopUpdateResponse], ctx, stopping context.Context) (func() (*pb.ImportDesktopUpdateRequest, error), func()) {
	ch := make(chan desktopReceipt)
	done := make(chan struct{})
	go func() {
		for {
			msg, err := stream.Recv()
			select {
			case ch <- desktopReceipt{msg: msg, err: err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	recv := func() (*pb.ImportDesktopUpdateRequest, error) {
		select {
		case <-stopping.Done():
			if ctx.Err() != nil {
				return nil, status.FromContextError(ctx.Err()).Err()
			}
			return nil, status.Error(codes.Unavailable, "the daemon is shutting down")
		case r := <-ch:
			return r.msg, r.err
		}
	}
	return recv, func() { close(done) }
}

func (s *Server) ImportDesktopUpdate(stream grpc.ClientStreamingServer[pb.ImportDesktopUpdateRequest, pb.ImportDesktopUpdateResponse]) error {
	ctx := stream.Context()
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 5*time.Minute {
		return status.Error(codes.InvalidArgument, "desktop import requires a deadline within five minutes")
	}
	if s.upd == nil {
		return status.Error(codes.FailedPrecondition, "updates are unavailable")
	}
	// Reading and authenticating the stream must not hold the exclusive update
	// lock: a slow or stalled sender would block every CLI/geo/desktop update.
	stopping, stop := s.stoppingContext(ctx)
	defer stop()
	recv, stopRecv := s.desktopReceiver(stream, ctx, stopping)
	defer stopRecv()
	if err := stopping.Err(); err != nil {
		if ctx.Err() != nil {
			return status.FromContextError(ctx.Err()).Err()
		}
		return status.Error(codes.Unavailable, "the daemon is shutting down")
	}
	first, err := recv()
	if err != nil {
		return err
	}
	if first.File != "" || len(first.Data) != 0 {
		return status.Error(codes.InvalidArgument, "first message must contain only signed metadata")
	}
	d, err := update.VerifyDesktopDescriptor(first.ManifestBytes, first.Signature, Version)
	if err != nil {
		return status.Error(codes.PermissionDenied, err.Error())
	}
	if s.xray.AssetDir() == "" {
		return status.Error(codes.FailedPrecondition, "no active geo directory")
	}
	dir, err := s.newDesktopStaging()
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := receiveDesktopFiles(dir, d, recv); err != nil {
		return err
	}
	if err := stopping.Err(); err != nil {
		if ctx.Err() != nil {
			return status.FromContextError(ctx.Err()).Err()
		}
		return status.Error(codes.Unavailable, "the daemon is shutting down")
	}

	release, err := s.lockUpdate()
	if err != nil {
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	defer release()
	if !s.beginCommit() {
		return status.Error(codes.Unavailable, "the daemon is shutting down")
	}
	commitDone := false
	endCommit := func() {
		if !commitDone {
			commitDone = true
			s.endCommit()
		}
	}
	defer endCommit()
	// Keep the bounded deadline but detach client cancellation and shutdown once
	// the commit starts: replacing the service must finish or roll back itself.
	commitCtx, cancelCommit := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancelCommit()
	if err := commitCtx.Err(); err != nil {
		return status.FromContextError(err).Err()
	}

	m := update.Masir{Binary: executable(), ServiceBinary: s.serviceBinary(), Privileged: s.id.Privileged, AssetDir: s.xray.AssetDir(),
		PreflightGeo: s.checkWithNewVersionAndGeo,
	}
	// A desktop commit can fail after service staging succeeded. Retrying must not
	// overwrite the previous release backups with the already staged new release.
	if desktopInstalledMatches(d, m.Binary, m.AssetDir) {
		if err := m.PreflightGeo(commitCtx, filepath.Join(dir, updatebundle.Names(runtime.GOOS)[0]), dir); err != nil {
			return err
		}
		if err := m.EnsureServiceReady(); err != nil {
			return status.Error(codes.FailedPrecondition, err.Error())
		}
		endCommit()
		return stream.SendAndClose(&pb.ImportDesktopUpdateResponse{Version: d.Version})
	}
	// A private runner supplies progress without exposing a partial import as a normal
	// downloadable job. Installation completes synchronously before staging is removed.
	runner := update.NewRunner(pb.UpdateTarget_UPDATE_TARGET_MASIR, dir)
	done := make(chan error, 1)
	if _, err := runner.Start(func(_ context.Context, r *update.Reporter) error {
		err := m.Install(commitCtx, r, dir)
		done <- err
		return err
	}); err != nil {
		return err
	}
	if err := <-done; err != nil {
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	endCommit()
	return stream.SendAndClose(&pb.ImportDesktopUpdateResponse{Version: d.Version})
}

// receiveDesktopFiles only writes the fixed component names, within signed size
// limits, into the daemon's private directory. It never executes incoming bytes.
func receiveDesktopFiles(dir string, d updatebundle.Descriptor, recv func() (*pb.ImportDesktopUpdateRequest, error)) error {
	for _, name := range updatebundle.Names(runtime.GOOS) {
		expected := d.Files[name]
		path := filepath.Join(dir, name)
		mode := os.FileMode(0o644)
		if name == updatebundle.Names(runtime.GOOS)[0] {
			mode = 0o755
		}
		f, err := openDesktopComponent(path, mode)
		if err != nil {
			return err
		}
		h := sha256.New()
		var received int64
		for received < expected.Size {
			chunk, e := recv()
			if e != nil {
				f.Close()
				if _, ok := status.FromError(e); ok {
					return e
				}
				return fmt.Errorf("receive %s: %w", name, e)
			}
			if chunk.File != name || len(chunk.Data) == 0 || len(chunk.Data) > 256<<10 || len(chunk.ManifestBytes) != 0 || len(chunk.Signature) != 0 || int64(len(chunk.Data)) > expected.Size-received {
				f.Close()
				return status.Error(codes.InvalidArgument, "invalid component chunk")
			}
			if _, e := io.MultiWriter(f, h).Write(chunk.Data); e != nil {
				f.Close()
				return e
			}
			received += int64(len(chunk.Data))
		}
		if err := f.Close(); err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
			return status.Error(codes.PermissionDenied, "component hash mismatch")
		}
	}
	if _, err := recv(); !errors.Is(err, io.EOF) {
		return status.Error(codes.InvalidArgument, "unexpected trailing component data")
	}
	return nil
}

// Shared by streaming and elevated imports: retrying identical verified bytes
// must never replace the original rollback backups with the new release. The geo
// files must also carry matching managed provenance; bytes matching the release
// after an interrupted geo commit without updated metadata still need the install
// path to repair provenance (and preserve the earlier rollback pair).
func desktopInstalledMatches(d updatebundle.Descriptor, binary, assets string) bool {
	for _, name := range updatebundle.Names(runtime.GOOS) {
		path := filepath.Join(assets, name)
		if name == updatebundle.Names(runtime.GOOS)[0] {
			path = binary
		}
		f, e := os.Open(path)
		if e != nil {
			return false
		}
		h := sha256.New()
		n, e := io.Copy(h, io.LimitReader(f, d.Files[name].Size+1))
		f.Close()
		if e != nil || n != d.Files[name].Size || hex.EncodeToString(h.Sum(nil)) != d.Files[name].SHA256 {
			return false
		}
	}
	managed, err := geopack.Managed(assets)
	return err == nil && managed
}
