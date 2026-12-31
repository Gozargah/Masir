//go:build !linux

package leftover

import "context"

// Look finds nothing: this is about Linux.
func Look(context.Context) Found { return Found{} }
