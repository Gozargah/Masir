package subs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
)

// Fetched is what a provider sent, for a Draft to use.
type Fetched struct {
	fetched
	configs []Config
}

// Fetch downloads the servers at rawURL and saves nothing.
func (m *Manager) Fetch(ctx context.Context, rawURL string) (*Fetched, error) {
	u, err := checkURL(rawURL)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	f, configs, err := m.download(ctx, u)
	if err != nil {
		return nil, err
	}
	return &Fetched{f, configs}, nil
}

// Draft is the subscriptions and the selection as a change to several of them would leave
// them. Nothing is saved, and nobody else sees it, until Commit. Unlike the manager's own
// methods it can so be tried out, and dropped.
type Draft struct {
	// subs are as they are listed, the person's own servers among them, but each with its
	// servers in the provider's order: that is what is saved, and what a name is looked up in.
	subs    []*Subscription
	before  map[string]*cachedSub
	changed map[string]bool // by id; added ones too
	removed []string

	unreadable int // subscriptions whose files can't be read, and so aren't in subs

	active, activeBefore Active
	damaged              error // why the saved selection can't be read
	wasDamaged           bool

	now time.Time
}

// Draft starts a change to what is saved now.
func (m *Manager) Draft() (*Draft, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	all, failed, err := m.listAsProvided()
	if err != nil {
		return nil, err
	}
	d := &Draft{unreadable: len(failed), before: map[string]*cachedSub{}, changed: map[string]bool{}, now: m.now()}
	for i := range all {
		d.subs = append(d.subs, &all[i])
		d.before[all[i].ID] = m.subCache[all[i].ID]
	}
	d.active, d.damaged = m.readActive()
	d.activeBefore, d.wasDamaged = d.active, d.damaged != nil
	return d, nil
}

// Subscriptions lists the providers' ones, in order. They are for reading only.
func (d *Draft) Subscriptions() []*Subscription {
	return slices.DeleteFunc(slices.Clone(d.subs), (*Subscription).Local)
}

// Unreadable is how many saved subscriptions can't be read, and so aren't listed.
func (d *Draft) Unreadable() int { return d.unreadable }

// Own lists the person's own servers.
func (d *Draft) Own() []Config { return d.Servers(LocalID) }

func (d *Draft) sub(id string) *Subscription {
	if i := slices.IndexFunc(d.subs, func(s *Subscription) bool { return s.ID == id }); i >= 0 {
		return d.subs[i]
	}
	return nil
}

// Servers lists the servers of a subscription.
func (d *Draft) Servers(id string) []Config {
	if s := d.sub(id); s != nil {
		return s.Configs
	}
	return nil
}

// Add adds a subscription with the servers in f, after the others, and returns its id.
func (d *Draft) Add(name, url string, interval uint32, f *Fetched) string {
	at := d.now
	for _, s := range d.subs { // the list is by age where the person didn't order it
		if !s.CreatedAt.Before(at) {
			at = s.CreatedAt.Add(time.Millisecond)
		}
	}
	s := &Subscription{ID: newID(), Name: cmp.Or(CleanText(name), f.title, hostOf(url)), URL: url,
		CustomIntervalMinutes: interval, CreatedAt: at, CheckedAt: d.now}
	s.applyFetch(f.fetched, f.configs, d.now)
	d.subs = append(d.subs, s)
	d.changed[s.ID] = true
	return s.ID
}

// Alter gives a subscription its name and interval, and with f the servers at url.
func (d *Draft) Alter(id, name, url string, interval uint32, f *Fetched) {
	s := d.sub(id)
	s.Name, s.CustomIntervalMinutes = name, interval
	d.changed[id] = true
	if f == nil {
		return
	}
	s.URL, s.CheckedAt = url, d.now
	s.applyFetch(f.fetched, f.configs, d.now)
	s.revision++ // a refresh that is still running has the servers of before
	if a := d.active; a.SubscriptionID == id && a.ConfigID != "" {
		if _, ok := s.config(a.ConfigID); !ok {
			if c, ok := activeReplacement(a, s.Configs); ok {
				d.active = c.Active(id)
			}
		}
	}
}

// Remove removes a subscription. A selected server of it keeps running from its copy.
func (d *Draft) Remove(id string) {
	d.subs = slices.DeleteFunc(d.subs, func(s *Subscription) bool { return s.ID == id })
	delete(d.changed, id)
	d.removed = append(d.removed, id)
}

// AddOwn puts servers before the person's own, and returns the new permanent id of each.
func (d *Draft) AddOwn(configs []Config) (ids []string) {
	if len(configs) == 0 {
		return nil
	}
	s := d.sub(LocalID)
	if s == nil {
		s = &Subscription{ID: LocalID, Name: localName, CreatedAt: d.now, UpdatedAt: d.now}
		d.subs = append(d.subs, s)
	}
	added := slices.Clone(configs)
	for i := range added {
		added[i] = withSourceName(added[i])
		added[i].ID, added[i].Latency = newID(), nil
		ids = append(ids, added[i].ID)
	}
	s.Configs = slices.Concat(added, s.Configs)
	d.changed[LocalID] = true
	return ids
}

// ReplaceOwn puts c in the place of the own server with its id.
func (d *Draft) ReplaceOwn(c Config) {
	s := d.sub(LocalID)
	i := slices.IndexFunc(s.Configs, func(old Config) bool { return old.ID == c.ID })
	c.Latency = nil
	if s.Configs[i].ContentID() == c.ContentID() {
		c.Latency = s.Configs[i].Latency
	}
	s.Configs[i] = withSourceName(c)
	d.changed[LocalID] = true
}

// RemoveOwn removes one of the person's own servers.
func (d *Draft) RemoveOwn(id string) {
	s := d.sub(LocalID)
	s.Configs = slices.DeleteFunc(s.Configs, func(c Config) bool { return c.ID == id })
	d.changed[LocalID] = true
}

// Find is Manager.Find for the draft.
func (d *Draft) Find(subID, configID, name string) (Config, bool) {
	s := d.sub(subID)
	if s == nil {
		return Config{}, false
	}
	if c, ok := s.config(configID); ok {
		return c, true
	}
	if name == "" || s.Local() {
		return Config{}, false
	}
	if i := slices.IndexFunc(s.Configs, func(c Config) bool { return c.Name == name && !c.Edited() }); i >= 0 {
		return s.Configs[i], true
	}
	return Config{}, false
}

// Active is Manager.Active for the draft.
func (d *Draft) Active() (Active, error) {
	if d.damaged != nil {
		return Active{}, d.damaged
	}
	if s := d.sub(d.active.SubscriptionID); s != nil {
		if c, ok := s.config(d.active.ConfigID); ok {
			return c.Active(s.ID), nil
		}
	}
	return d.active, nil
}

// Select makes c the active server. That also repairs a selection that can't be read.
func (d *Draft) Select(subID string, c Config) {
	d.active, d.damaged = c.Active(subID), nil
}

// Commit saves the draft and more as one change: all of it, or none. It fails with
// ErrChanged when something the draft changes was changed meanwhile.
func (m *Manager) Commit(d *Draft, journal string, more []userfs.File) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	files := slices.Clone(more)
	encoded := map[string]Subscription{}
	for _, s := range d.subs {
		if !d.changed[s.ID] {
			continue
		}
		if err := m.unchangedSince(d, s.ID); err != nil {
			return err
		}
		if s.Local() {
			if len(s.Configs) == 0 { // an empty list has no file
				files = append(files, userfs.File{Path: m.path(s.ID)})
				continue
			}
			s.UpdatedAt, s.LastError = m.now(), ""
			s.revision++
		} else if err := m.checkUniqueURLLocked(s.URL, s.ID); err != nil && !m.replaced(d, s) {
			return fmt.Errorf("%w: %w", ErrChanged, err)
		}
		persisted, raw, err := encode(s)
		if err != nil {
			return err
		}
		encoded[s.ID] = persisted
		files = append(files, userfs.File{Path: m.path(s.ID), Data: raw})
	}
	for _, id := range d.removed {
		if err := m.unchangedSince(d, id); err != nil {
			return err
		}
		files = append(files, userfs.File{Path: m.path(id)})
	}

	was, readErr := m.readActive()
	if (readErr != nil) != d.wasDamaged || !sameActive(was, d.activeBefore) {
		return fmt.Errorf("the selected server %w", ErrChanged)
	}
	active, err := d.Active()
	if err != nil {
		return err
	}
	if readErr != nil || !sameActive(active, was) {
		if readErr != nil { // keep the damaged one, as ReplaceDamagedActive does
			raw, err := userfs.ReadFile(m.activePath)
			if err != nil {
				return errors.Join(readErr, err)
			}
			files = append(files, userfs.File{Path: m.activePath + ".bad", Data: raw})
		}
		raw, err := json.MarshalIndent(active, "", "  ")
		if err != nil {
			return err
		}
		files = append(files, userfs.File{Path: m.activePath, Data: raw})
		m.activeKnown = false
	}

	if err := userfs.WriteTogether(journal, files); err != nil {
		return err
	}
	for _, s := range d.subs {
		if persisted, ok := encoded[s.ID]; ok {
			m.saved(s, persisted)
			if s.LastError == "" {
				delete(m.failures, s.ID)
			}
		}
	}
	for _, id := range d.removed {
		delete(m.subCache, id)
		delete(m.failures, id)
		m.forgetOrder(id)
	}
	if len(d.Own()) == 0 {
		delete(m.subCache, LocalID)
		if d.changed[LocalID] {
			m.forgetOrder(LocalID)
		}
	}
	// The order isn't part of the change: listing copes with one that is behind.
	for _, s := range d.subs {
		if d.changed[s.ID] && !s.Local() {
			m.keepServerOrder(s)
		}
	}
	m.keepOrder() // a place for the new ones
	return nil
}

// unchangedSince fails when the subscription isn't what d started from. Expects m.mu held.
func (m *Manager) unchangedSince(d *Draft, id string) error {
	cur, err := m.loadCached(id)
	if errors.Is(err, ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		cur, err = nil, nil
	}
	if err != nil {
		return err
	}
	if cur != d.before[id] {
		return fmt.Errorf("a subscription %w", ErrChanged)
	}
	return nil
}

// replaced reports whether the subscription that has s's address on disk gives it up in d.
func (m *Manager) replaced(d *Draft, s *Subscription) bool {
	for id, cs := range d.before {
		if id != s.ID && cs != nil && cs.sub.URL == s.URL {
			now := d.sub(id)
			return now == nil || now.URL != s.URL
		}
	}
	return false
}
