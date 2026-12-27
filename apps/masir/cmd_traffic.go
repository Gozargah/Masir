package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"
)

// cmdTraffic shows how much passes through masir, every second until Ctrl-C.
func cmdTraffic(a args) error {
	st, err := currentStatus()
	if err != nil {
		return err
	}
	if !st.XrayRunning {
		return advised("masir is off, so nothing passes through it.", "Turn it on:", "masir connect")
	}
	c, err := daemon()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(appCtx)
	defer cancel()
	stream, err := c.WatchTraffic(ctx, &pb.WatchTrafficRequest{})
	if err != nil {
		return err
	}

	show := func(t *pb.WatchTrafficResponse) error {
		_, err := fmt.Println(trafficLine(t))
		return err
	}
	switch {
	case a.boolean("json", false):
		enc := json.NewEncoder(os.Stdout)
		show = func(t *pb.WatchTrafficResponse) error {
			return enc.Encode(map[string]uint64{"downloadBytesPerSecond": t.DownlinkBps, "uploadBytesPerSecond": t.UplinkBps,
				"downloadBytes": t.DownlinkTotal, "uploadBytes": t.UplinkTotal})
		}
	case ui.Interactive():
		fmt.Println(ui.Bold("Traffic") + ui.Dim("  since masir turned on · Ctrl-C to stop"))
		live := ui.NewLive(ui.LiveRow{Label: "Download", Idle: "waiting"}, ui.LiveRow{Label: "Upload", Idle: "waiting"})
		defer live.Stop()
		show = func(t *pb.WatchTrafficResponse) error {
			live.Set(0, trafficText(t.DownlinkBps, t.DownlinkTotal))
			live.Set(1, trafficText(t.UplinkBps, t.UplinkTotal))
			return nil
		}
	}
	for {
		t, err := stream.Recv()
		if ctx.Err() != nil || errors.Is(err, io.EOF) || status.Code(err) == codes.Canceled {
			return nil // Ctrl-C, or the daemon stopped
		}
		if err != nil {
			return err
		}
		if err := show(t); err != nil {
			return err
		}
	}
}

func trafficText(perSecond, total uint64) string {
	return ui.Pad(formatBytes(int64(perSecond))+"/s", 12) + ui.Dim(formatBytes(int64(total)))
}

func trafficLine(t *pb.WatchTrafficResponse) string {
	return fmt.Sprintf("down %s/s (%s)  up %s/s (%s)", formatBytes(int64(t.DownlinkBps)), formatBytes(int64(t.DownlinkTotal)),
		formatBytes(int64(t.UplinkBps)), formatBytes(int64(t.UplinkTotal)))
}
