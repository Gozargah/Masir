package systemdns

// SocketMark is on every socket Xray dials with. Its bits stay clear of those that
// Tailscale (0xff0000), WireGuard (0xca6c) and Kubernetes (0xc000) use.
const SocketMark = 0x353
