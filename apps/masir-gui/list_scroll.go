package main

import "github.com/egoist/mygo/ui"

// indexedList owns its wheel handler so it preserves virtual scrolling while
// containing gestures at either boundary.
func containListScroll(list ui.Element) ui.Element { return list }
