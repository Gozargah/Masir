package subs

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/order"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
)

// The order the user gave the subscriptions, and the servers of each, is a file of its own,
// so a move is one small write and a refresh, which rewrites a subscription, can't touch it.
// It lies beside the subscriptions; validID keeps it out of their list. Every subscription
// gets its place there when it is added (keepOrder); the servers of one only when they are
// moved. A new subscription goes last, and My Servers first.

type savedOrder struct {
	Subscriptions []string `json:"subscriptions"`
	// LocalPlaced says that My Servers is where this masir or the person put it. Earlier ones
	// put it after the subscriptions that were there, which placeLocal corrects once.
	LocalPlaced bool `json:"localPlaced,omitempty"`
	// Servers has the config IDs of each provider subscription the user reordered, by its
	// ID. The subscription itself keeps the provider's order: finding a rotated server by
	// its name (Find, reconcileConfigIDs) goes by which of its namesakes comes first there,
	// so a move can't lead a pinned rule to another server.
	Servers map[string][]string `json:"servers,omitempty"`
}

func (m *Manager) orderPath() string { return filepath.Join(m.dir, "order.json") }

// readOrder returns the saved order, which may name subscriptions that are gone and lack
// new ones. A file that isn't an order counts as none: the next move replaces it. Expects
// m.mu held.
func (m *Manager) readOrder() (savedOrder, error) {
	o, _, err := m.loadOrder()
	return o, err
}

// loadOrder is readOrder that also reports a file that is there and isn't an order.
func (m *Manager) loadOrder() (o savedOrder, damaged bool, err error) {
	raw, err := userfs.ReadFile(m.orderPath())
	if errors.Is(err, fs.ErrNotExist) {
		return savedOrder{}, false, nil
	}
	if err != nil {
		return savedOrder{}, false, fmt.Errorf("read the subscriptions' order: %w", err)
	}
	if err := json.Unmarshal(raw, &o); err != nil {
		m.log("warn", "the subscriptions' order is unreadable; listing them by age and their servers as the providers do: "+err.Error())
		return savedOrder{}, true, nil
	}
	return o, false, nil
}

// keepOrder saves the place of every subscription that has none yet: after the others, by
// age, which is where listing shows it anyway. A subscription's age is in its own file, so
// one without a saved place whose file can't be read for a while came back last after the
// next move. It runs when a subscription is new, and at the start (KeepOrder) for those from
// before places were saved this early. A file that isn't an order is left for the next move
// to replace, and a failure is only logged: the list is the same without the file. Expects
// m.mu held.
func (m *Manager) keepOrder() {
	saved, damaged, err := m.loadOrder()
	if err != nil {
		m.log("warn", err.Error())
		return
	}
	if damaged {
		return
	}
	subs, failed, err := m.listLocked(saved)
	if err != nil {
		m.log("warn", "save the subscriptions' order: "+err.Error())
		return
	}
	was := saved.Subscriptions
	placed := saved.LocalPlaced || !slices.Contains(was, LocalID)
	if !placed {
		saved.Subscriptions = placeLocal(subs, was)
	}
	next := movable(subs, saved.Subscriptions, failed)
	if placed && slices.Equal(next, was) {
		return
	}
	saved.Subscriptions = next
	if err := m.writeOrder(saved); err != nil {
		m.log("warn", err.Error())
	}
}

// placeLocal puts My Servers first in an order that an earlier masir saved, if nobody arranged
// it: that masir saved every place by itself, so an order by age isn't a choice. Any other
// order is, and stays.
func placeLocal(subs []Subscription, saved []string) []string {
	added := make(map[string]time.Time, len(subs))
	for i := range subs {
		added[subs[i].ID] = subs[i].CreatedAt
	}
	var last time.Time
	for _, id := range saved {
		at, known := added[id]
		if !known {
			continue
		}
		if at.Before(last) {
			return saved
		}
		last = at
	}
	rest := slices.DeleteFunc(slices.Clone(saved), func(id string) bool { return id == LocalID })
	return slices.Insert(rest, 0, LocalID)
}

// KeepOrder is keepOrder for the start of the daemon, once Log is set: what goes wrong then
// should be in the log.
func (m *Manager) KeepOrder() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.keepOrder()
}

// writeOrder expects m.mu held.
func (m *Manager) writeOrder(o savedOrder) error {
	o.LocalPlaced = true
	raw, err := json.MarshalIndent(o, "", "  ")
	if err != nil {
		return err
	}
	if err := userfs.Write(m.orderPath(), raw); err != nil {
		return fmt.Errorf("save the subscriptions' order: %w", err)
	}
	return nil
}

// sortSaved puts subs in the saved order, then those it doesn't name by age, so a new
// subscription is last. My Servers is first until it has a place: what a person added
// themselves comes before what came with a subscription.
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
		case a.Local() && !savedA:
			return -1
		case b.Local() && !savedB:
			return 1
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
	current := movable(subs, saved.Subscriptions, failed)
	next, err := order.Move(current, ids, before)
	if err != nil {
		return false, fmt.Errorf("move subscriptions: %w", err)
	}
	if slices.Equal(next, current) {
		return false, nil
	}
	saved.Subscriptions = next
	return true, m.writeOrder(saved)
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
	if !slices.Contains(saved, LocalID) {
		add(LocalID)
	}
	for _, id := range saved {
		add(id)
	}
	for i := range subs {
		add(subs[i].ID)
	}
	return out
}

// forgetOrder drops a removed subscription and the order of its servers, so My Servers, whose
// ID never changes, is new again when it is refilled. A failure leaves names that listing
// ignores. Expects m.mu held.
func (m *Manager) forgetOrder(id string) {
	saved, err := m.readOrder()
	if err == nil {
		_, servers := saved.Servers[id]
		if !servers && !slices.Contains(saved.Subscriptions, id) {
			return
		}
		// All of them: a file edited by hand may repeat it.
		saved.Subscriptions = slices.DeleteFunc(saved.Subscriptions, func(listed string) bool { return listed == id })
		delete(saved.Servers, id)
		err = m.writeOrder(saved)
	}
	if err != nil {
		m.log("warn", err.Error())
	}
}

func configIDs(configs []Config) []string {
	ids := make([]string, len(configs))
	for i := range configs {
		ids[i] = configs[i].ID
	}
	return ids
}

// followProvider brings saved, the order the user gave a provider's servers, up to the
// provider's list now: servers still there keep their places, those that are gone are
// dropped, and a new one goes right after the server it follows in the provider's list, or
// first if it follows none. It is nil when none of the servers in saved is left, as nothing
// of the user's order is then.
func followProvider(saved, provider []string) []string {
	there := make(map[string]bool, len(provider))
	for _, id := range provider {
		there[id] = true
	}
	known := make(map[string]bool, len(saved))
	kept := make([]string, 0, len(provider))
	for _, id := range saved {
		if there[id] && !known[id] {
			known[id] = true
			kept = append(kept, id)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	// Each new server by the one it follows, which may be new too: a run of them stays one.
	after := make(map[string]string)
	previous, placed := "", map[string]bool{"": true}
	for _, id := range provider {
		if placed[id] {
			continue
		}
		placed[id] = true
		if !known[id] {
			after[previous] = id
		}
		previous = id
	}
	out := make([]string, 0, len(provider))
	addNew := func(previous string) {
		for id, ok := after[previous]; ok; id, ok = after[id] {
			out = append(out, id)
		}
	}
	addNew("")
	for _, id := range kept {
		out = append(out, id)
		addNew(id)
	}
	return out
}

// arrange puts the servers of s, which are in the provider's order, in the user's, if there
// is one. Only what leaves the manager is arranged; what it saves is not.
func (o savedOrder) arrange(s *Subscription) {
	saved := o.Servers[s.ID]
	if len(saved) == 0 || s.Local() {
		return // most have none, and there may be thousands of servers
	}
	order := followProvider(saved, configIDs(s.Configs))
	if order == nil {
		return
	}
	s.Reordered = true
	sortConfigs(s.Configs, order)
}

func sortConfigs(configs []Config, order []string) {
	at := make(map[string]int, len(order))
	for i, id := range order {
		at[id] = i
	}
	slices.SortStableFunc(configs, func(a, b Config) int { return cmp.Compare(at[a.ID], at[b.ID]) })
}

// arranged is a copy of s as clients see it. Expects m.mu held.
func (m *Manager) arranged(s *Subscription) *Subscription {
	s = cloneSub(s)
	saved, err := m.readOrder()
	if err != nil {
		m.log("warn", err.Error()) // the order is not worth losing the servers for
	}
	saved.arrange(s)
	return s
}

// keepServerOrder settles the places of s's servers after its list changed, so that they are
// the same whatever the provider does next. If that can't be saved, listing works them out
// from the order as it was. Expects m.mu held.
func (m *Manager) keepServerOrder(s *Subscription) {
	saved, err := m.readOrder()
	if err == nil {
		was, reordered := saved.Servers[s.ID]
		if !reordered {
			return
		}
		now := followProvider(was, configIDs(s.Configs))
		if slices.Equal(now, was) {
			return
		}
		if now == nil {
			delete(saved.Servers, s.ID)
		} else {
			saved.Servers[s.ID] = now
		}
		err = m.writeOrder(saved)
	}
	if err != nil {
		m.log("warn", err.Error())
	}
}

// MoveConfigs puts the servers ids of a subscription, as a block, before the one named, or
// last when before is empty, and reports whether that changed the order. My Servers is
// itself reordered; a provider's list is left as it came, with the user's order beside it.
// Nothing that runs depends on either, so OnChange, which rebuilds the config, isn't called.
func (m *Manager) MoveConfigs(subID string, ids []string, before string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.load(subID)
	if err != nil {
		return false, err
	}
	saved, err := m.readOrder()
	if err != nil {
		return false, err // moving from a guess would lose the order that is there
	}
	provider := configIDs(s.Configs)
	current := provider
	if !s.Local() {
		if order := followProvider(saved.Servers[subID], provider); order != nil {
			current = order
		}
	}
	next, err := order.Move(current, ids, before)
	if err != nil {
		return false, fmt.Errorf("move servers of %q: %w", s.Name, err)
	}
	if slices.Equal(next, current) {
		return false, nil
	}
	if s.Local() {
		sortConfigs(s.Configs, next)
		s.revision++
		return true, m.save(s)
	}
	if slices.Equal(next, provider) {
		delete(saved.Servers, subID) // moved back by hand: there is nothing to reset
	} else {
		if saved.Servers == nil {
			saved.Servers = map[string][]string{}
		}
		saved.Servers[subID] = next
	}
	return true, m.writeOrder(saved)
}

// ResetConfigs lists a provider's servers in the provider's order again, and reports whether
// there was another one.
func (m *Manager) ResetConfigs(subID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.load(subID)
	if err != nil {
		return false, err
	}
	if s.Local() {
		return false, fmt.Errorf("%s has no provider whose order it could follow: %w", localName, ErrInvalid)
	}
	saved, err := m.readOrder()
	if err != nil {
		return false, err
	}
	if _, reordered := saved.Servers[subID]; !reordered {
		return false, nil
	}
	delete(saved.Servers, subID)
	return true, m.writeOrder(saved)
}
