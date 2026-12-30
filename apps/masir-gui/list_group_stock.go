//go:build !mygo_patched

package main

import "github.com/egoist/mygo/ui"

// keepInGroup needs the mygo-list-reorder-within patch in patches/; see its counterpart
// beside this file.
func keepInGroup(*ui.ListElement[int, any], func(row int) (first, end int)) {}
