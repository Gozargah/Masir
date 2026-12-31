package paths

import "path/filepath"

// InboundFile says whether the connections that others open to this machine can stay outside
// the tunnel that runs. Only root can find that out, so the daemon writes it when the tunnel
// comes up, for `masir connect` and `masir doctor` to read. It holds one of the values below.
var InboundFile = filepath.Join(PrivilegedRunDir, "inbound")

const (
	InboundOK      = "ok"
	InboundNoUDP   = "udp"      // no /dev/bpf, so UDP answers can't be told from questions
	InboundPFState = "if-bound" // pf drops answers inside the tunnel's interface
)
