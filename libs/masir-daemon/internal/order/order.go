// Package order moves items of a list the user can reorder. A move names the item it goes
// before, not a position: a position goes stale when an item is added, removed or refreshed
// between listing and moving.
package order

import (
	"errors"
	"fmt"
	"slices"
)

var (
	ErrNotFound = errors.New("not found")
	ErrInvalid  = errors.New("invalid argument")
)

// Move returns all with ids, as a block in the order given, before the item before, or at
// the end when before is empty. It fails, and nothing moves, when an ID or before isn't in
// all, or when they contradict each other. all is not changed.
func Move(all, ids []string, before string) ([]string, error) {
	if len(ids) == 0 {
		return nil, fmt.Errorf("nothing to move: %w", ErrInvalid)
	}
	moving := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !slices.Contains(all, id) {
			return nil, fmt.Errorf("%q: %w", id, ErrNotFound)
		}
		if moving[id] {
			return nil, fmt.Errorf("%q is listed twice: %w", id, ErrInvalid)
		}
		moving[id] = true
	}
	if moving[before] {
		return nil, fmt.Errorf("%q can't go before itself: %w", before, ErrInvalid)
	}
	rest := slices.DeleteFunc(slices.Clone(all), func(id string) bool { return moving[id] })
	at := len(rest)
	if before != "" {
		if at = slices.Index(rest, before); at < 0 {
			return nil, fmt.Errorf("%q to move before: %w", before, ErrNotFound)
		}
	}
	return slices.Insert(rest, at, ids...), nil
}
