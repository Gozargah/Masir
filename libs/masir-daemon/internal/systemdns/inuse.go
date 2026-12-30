package systemdns

import "errors"

// ErrInUse says that another process has taken over the system's DNS, or is about to.
// What it set up is not for anybody else to restore.
var ErrInUse = errors.New("another daemon owns the system DNS")
