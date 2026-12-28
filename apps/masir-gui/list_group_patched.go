//go:build mygo_patched

package main

import "github.com/egoist/mygo/ui"

// keepInGroup keeps the line that shows where a dragged row would go inside the row's
// group. Only a build with the mygo-list-reorder-within patch compiles this. With the stock
// MyGo of the headless tests the line follows the pointer, and indexedList brings the drop
// back into the group, to the same place.
func keepInGroup(list *ui.ListElement[int, any], group func(row int) (first, end int)) {
	list.ReorderWithin(group)
}
