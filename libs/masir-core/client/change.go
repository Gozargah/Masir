package client

import pb "github.com/Gozargah/Masir/libs/masir-proto/gen/masir/daemon/v1"

// Applies reports whether reply, which may be a nil pointer, answers a change that the daemon
// applies to what runs. Such a change waits its turn behind others and then for Xray, which
// can't be told to hurry or to stop.
//
// So a client sets no deadline for one. Its own clock says "still working" after
// limits.Action, and the call goes on until the daemon answers or the person gives up. That
// makes the end of the call's context mean what the daemon takes it for: a change that still
// waits for its turn then is dropped, and one that has begun is finished and saved.
func Applies(reply any) bool {
	switch reply.(type) {
	case *pb.SetPowerResponse, *pb.SetTunEnabledResponse, *pb.StartTunTrialResponse,
		*pb.SetFallbackResponse, *pb.UpdateSettingsResponse, *pb.SelectConfigResponse,
		*pb.AddRoutingResponse, *pb.RemoveRoutingResponse, *pb.AlterRoutingResponse,
		*pb.MoveRoutingResponse, *pb.MoveRulesResponse, *pb.SetRuleEnabledResponse,
		*pb.AddInboundResponse, *pb.RemoveInboundResponse, *pb.AlterInboundResponse,
		*pb.AddOutboundResponse, *pb.RemoveOutboundResponse, *pb.AlterOutboundResponse,
		*pb.AlterLocalConfigResponse, *pb.RemoveLocalConfigResponse, *pb.RemoveSubscriptionResponse:
		return true
	}
	return false
}
