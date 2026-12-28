package daemon

import "github.com/Gozargah/Masir/libs/masir-daemon/internal/identity"

// tidyOutput does nothing on Windows: the background daemon's log is already in the
// person's own directory, and its append-only handle can't shorten the file.
func tidyOutput(string, identity.Identity) bool { return false }
