package limits

import "time"

// Links bounds reading servers from links, a file or a paste. Nothing is fetched for it, so
// it is shorter than an Action.
const Links = 15 * time.Second
