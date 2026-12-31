package xray

// BindSocket uses the interface found last on Windows. The daemon's TUN finds it again when
// Windows reports a change; a helper has no TUN of its own to do that.
func refreshOutbound(binder probeSocketBinder) {
	if b, ok := binder.(interface{ Update() }); ok {
		b.Update()
	}
}
