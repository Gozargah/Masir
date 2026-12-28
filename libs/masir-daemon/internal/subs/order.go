package subs

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/order"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
)

// The order the user gave the subscriptions is a file of its own, so a move is one small
// write and a refresh, which rewrites a subscription, can't touch it. It lies beside the
// subscriptions; validID keeps it out of their list. There is none until the first move.

type savedOrder struct {
	Subscriptions []string `json:"subscriptions"`
}

func (m *Manager) orderPath() string { return filepath.Join(m.dir, "order.json") }

// readOrder returns the saved order, which may name subscriptions that are gone and lack
// new ones. A file that isn't an order counts as none: the next move replaces it. Expects
// m.mu held.
func (m *Manager) readOrder() ([]string, error) {
	raw, err := userfs.ReadFile(m.orderPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the subscriptions' order: %w", err)
	}
	var o savedOrder
	if err := json.Unmarshal(raw, &o); err != nil {
		m.log("warn", "the subscriptions' order is unreadable; listing them by age: "+err.Error())
		return nil, nil
	}
	return o.Subscriptions, nil
}

// writeOrder expects m.mu held.
func (m *Manager) writeOrder(ids []string) error {
	raw, err := json.MarshalIndent(savedOrder{Subscriptions: ids}, "", "  ")
	if err != nil {
		return err
	}
	if err := userfs.Write(m.orderPath(), raw); err != nil {
		return fmt.Errorf("save the subscriptions' order: %w", err)
	}
	return nil
}

// sortSaved puts subs in the saved order, then those it doesn't name by age, so a new
// subscription is last.
func sortSaved(subs []Subscription, saved []string) {
	at := make(map[string]int, len(saved))
	for i, id := range saved {
		if _, twice := at[id]; !twice {
			at[id] = i
		}
	}
	slices.SortStableFunc(subs, func(a, b Subscription) int {
		i, savedA := at[a.ID]
		j, savedB := at[b.ID]
		switch {
		case savedA && savedB:
			return cmp.Compare(i, j)
		case savedA:
			return -1
		case savedB:
			return 1
		}
		return a.CreatedAt.Compare(b.CreatedAt)
	})
}

// Move puts the subscriptions ids, as a block, before the one named, or last when before is
// empty, and reports whether that changed the order. Only the order is written: nothing
// that runs depends on it, so OnChange, which rebuilds the config, isn't called.
func (m *Manager) Move(ids []string, before string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	saved, err := m.readOrder()
	if err != nil {
		return false, err // moving from a guess would lose the order that is there
	}
	subs, failed, err := m.listLocked(saved)
	if err != nil {
		return false, err
	}
	current := movable(subs, saved, failed)
	next, err := order.Move(current, ids, before)
	if err != nil {
		return false, fmt.Errorf("move subscriptions: %w", err)
	}
	if slices.Equal(next, current) {
		return false, nil
	}
	return true, m.writeOrder(next)
}

// movable returns the IDs of subs, which are in the saved order, with those whose file can't
// be read now in the places they had: they come back when it can.
func movable(subs []Subscription, saved, failed []string) []string {
	there := make(map[string]bool, len(subs)+len(failed))
	for i := range subs {
		there[subs[i].ID] = true
	}
	for _, id := range failed {
		there[id] = true
	}
	out := make([]string, 0, len(there))
	add := func(id string) {
		if there[id] {
			there[id] = false
			out = append(out, id)
		}
	}
	for _, id := range saved {
		add(id)
	}
	for i := range subs {
		add(subs[i].ID)
	}
	return out
}

// forgetOrder drops a removed subscription, so My Servers, whose ID never changes, is new
// again when it is refilled. A failure leaves a name that listing ignores. Expects m.mu held.
func (m *Manager) forgetOrder(id string) {
	saved, err := m.readOrder()
	if err == nil {
		i := slices.Index(saved, id)
		if i < 0 {
			return
		}
		err = m.writeOrder(slices.Delete(saved, i, i+1))
	}
	if err != nil {
		m.log("warn", err.Error())
	}
}
