package transport

// Peer is the user allowed to connect besides root (or, on Windows, LocalSystem and
// Administrators): the user the daemon serves.
type Peer struct {
	UID, GID int    // Unix
	SID      string // Windows
}

// Refuse keeps a test binary away from the daemons of the machine it runs on. Every client
// connects through this package, so an error for an endpoint holds for all of them. Nil
// outside tests.
var Refuse func(endpoint string) error

func refused(endpoint string) error {
	if Refuse == nil {
		return nil
	}
	return Refuse(endpoint)
}
