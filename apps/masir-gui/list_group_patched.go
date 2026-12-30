//go:build mygo_patched

package main

import "github.com/egoist/mygo/ui"

// keepInGroup has only the rows of a dragged row's group make room for it. Only a build with
// the mygo-list-reorder-within patch compiles this. The stock MyGo of the headless tests
// draws a line, which follows the pointer out of the group, and indexedList brings the drop
// back into it, to the same place.
func keepInGroup(list *ui.ListElement[int, any], group func(row int) (first, end int)) {
	list.ReorderWithin(group)
}
