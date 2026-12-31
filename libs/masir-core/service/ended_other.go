//go:build !linux && !freebsd

package service

import "context"

// Ended is asked where a killed daemon leaves something behind; see package leftover. No is
// the careful answer: nothing is repaired then.
func Ended(context.Context) bool { return false }
