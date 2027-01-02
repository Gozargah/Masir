package subs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
)

// The first edit of a provider's server makes two of it: the person's version, under the ID the
// server had, and right after it the provider's, under a new one. So whatever names the server
// (the selection, a rule, a favourite, the order) goes on with the edit, and no refresh touches
// it: only the provider's servers are matched with what a fetch brings. When the edit ends, the
// provider's version has the ID again.

// Edited reports whether c is the person's version of a provider's server.
func (c *Config) Edited() bool { return c.EditedFrom != "" }

// providers returns the servers in configs that are the provider's, and the IDs of the others.
func providers(configs []Config) (own []Config, edited []string) {
	if !slices.ContainsFunc(configs, func(c Config) bool { return c.Edited() }) {
		return configs, nil // most have none, and there may be thousands of servers
	}
	for _, c := range configs {
		if c.Edited() {
			edited = append(edited, c.ID)
		} else {
			own = append(own, c)
		}
	}
	return own, edited
}

// withEdited puts the edited servers in had among next, which is what the provider lists now
// under reconciled IDs. Each goes before the provider's version of it. One without that stays
// behind the server it followed.
func withEdited(had, next []Config) []Config {
	_, edited := providers(had)
	if len(edited) == 0 {
		return next
	}
	listed := make(map[string]bool, len(next))
	for _, c := range next {
		listed[c.ID] = true
	}
	before, after := map[string][]Config{}, map[string][]Config{}
	previous := ""
	for _, c := range had {
		switch {
		case !c.Edited():
			if listed[c.ID] {
				previous = c.ID
			}
		case listed[c.EditedFrom]:
			before[c.EditedFrom] = append(before[c.EditedFrom], c)
		default:
			after[previous] = append(after[previous], c)
		}
	}
	out := append(make([]Config, 0, len(next)+len(edited)), after[""]...)
	for _, c := range next {
		out = append(append(append(out, before[c.ID]...), c), after[c.ID]...)
	}
	return out
}

// Document is the JSON a person edits c in. It describes c alone, whatever document the
// provider sent it in.
func (c Config) Document() (json.RawMessage, error) {
	own, err := standalone(c)
	if err != nil {
		if len(c.SourceJSON) > 0 { // what the provider sent is still worth a look
			return c.SourceJSON, nil
		}
		return nil, err
	}
	return own.SourceJSON, nil
}

// Edit works out a changed server without saving it. It returns the server as it is now
// too, so the caller can put it back. Both are for Replace.
func (m *Manager) Edit(subID, configID string, name *string, raw []byte, expectedContentID string) (prev, next Config, err error) {
	if prev, err = m.Config(subID, configID); err != nil {
		return Config{}, Config{}, err
	}
	if expectedContentID != "" && expectedContentID != prev.ContentID() {
		return Config{}, Config{}, fmt.Errorf("%q %w", prev.Name, ErrChanged)
	}
	next = prev
	if raw != nil {
		if next, err = parseEdited(raw); err != nil {
			return Config{}, Config{}, err
		}
		// The document names the server. One without a name keeps the name it had.
		if sourceName(raw) == "" && prev.Name != fallbackName(prev) {
			next.Name = prev.Name
		}
		next.ID = prev.ID
		if next.ContentID() == prev.ContentID() {
			next.Latency = prev.Latency
		}
	}
	if name != nil {
		if next.Name = CleanText(*name); next.Name == "" {
			return Config{}, Config{}, fmt.Errorf("name can't be empty: %w", ErrInvalid)
		}
	}
	next = withSourceName(next)
	if subID == LocalID {
		return prev, next, nil
	}

	s, err := m.Get(subID)
	if err != nil {
		return Config{}, Config{}, err
	}
	theirs, listed := prev, true
	if prev.Edited() {
		theirs, listed = s.config(prev.EditedFrom)
		next.EditedFrom = prev.EditedFrom
	} else {
		// The ID it would have if it came back after the provider dropped it, so that the
		// two versions find each other again.
		used := make(map[string]bool, len(s.Configs))
		for _, c := range s.Configs {
			used[c.ID] = true
		}
		next.EditedFrom = unusedID(prev.ContentID(), used)
	}
	if listed && next.Name == theirs.Name && next.ContentID() == theirs.ContentID() && sameDocument(next, theirs) {
		next = theirs // what the provider lists isn't an edit
		next.ID = prev.ID
	}
	return prev, next, nil
}

func sameDocument(a, b Config) bool {
	compact := func(c Config) []byte {
		var out bytes.Buffer
		doc, err := c.Document()
		if err != nil || json.Compact(&out, doc) != nil {
			return nil
		}
		return out.Bytes()
	}
	x, y := compact(a), compact(b)
	return x != nil && bytes.Equal(x, y)
}

// Replace saves c over was, the server with its ID. It fails with ErrChanged when that is
// another one by now: a refresh can come between.
func (m *Manager) Replace(subID string, was, c Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.load(subID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(s.Configs, func(old Config) bool { return old.ID == c.ID })
	if i < 0 {
		return fmt.Errorf("config %q: %w", c.ID, ErrNotFound)
	}
	now := s.Configs[i]
	if now.Name != was.Name || now.ContentID() != was.ContentID() || now.Edited() != was.Edited() {
		return fmt.Errorf("%q %w", was.Name, ErrChanged)
	}
	if s.Local() {
		if now.ContentID() == c.ContentID() {
			c.Latency = now.Latency
		}
		s.Configs[i] = c
		return m.saveLocal(s)
	}
	switch {
	case c.Edited():
		c.Latency = now.Latency // it keeps its last one, as it keeps its place and its star
		if !now.Edited() {
			if _, taken := s.config(c.EditedFrom); taken {
				return fmt.Errorf("%q %w", was.Name, ErrChanged)
			}
			now.ID = c.EditedFrom
			s.Configs = slices.Insert(s.Configs, i+1, now)
			follow(s.Configs, c.ID, now.ID)
		}
		s.Configs[i] = c
	case now.Edited():
		return m.endEdit(s, i)
	default:
		return nil // it was the provider's, and still is
	}
	return m.saveEdits(s)
}

// follow has the edits of the provider's server from belong to the one with the ID to.
func follow(configs []Config, from, to string) {
	for i := range configs {
		if configs[i].EditedFrom == from {
			configs[i].EditedFrom = to
		}
	}
}

// endEdit takes the person's version at i out of s. The provider's gets its ID, and with it
// whatever names the server; if there is none, the server is gone. Expects m.mu held.
func (m *Manager) endEdit(s *Subscription, i int) error {
	ended := s.Configs[i]
	s.Configs = slices.Delete(s.Configs, i, i+1)
	theirs := slices.IndexFunc(s.Configs, func(c Config) bool { return c.ID == ended.EditedFrom })
	if theirs >= 0 {
		s.Configs[theirs].ID = ended.ID
		follow(s.Configs, ended.EditedFrom, ended.ID)
	}
	if err := m.saveEdits(s); err != nil || theirs < 0 {
		return err
	}
	// Rules find it by its name. The selection would only do so at the next refresh.
	a, err := m.readActive()
	if err == nil && a.SubscriptionID == s.ID && a.ConfigID == ended.EditedFrom {
		now, _ := s.config(ended.ID)
		err = m.writeActive(now.Active(s.ID))
	}
	if err != nil {
		m.log("error", "save selection: "+err.Error())
	}
	return nil
}

// saveEdits saves s after an edit. Its revision stays: a fetch that is running brings the
// provider's servers, and the edits are put among those. Expects m.mu held.
func (m *Manager) saveEdits(s *Subscription) error {
	if err := m.save(s); err != nil {
		return err
	}
	m.keepServerOrder(s)
	return nil
}

// RemoveConfig deletes one of the person's own servers, or their version of a provider's. A
// selected server that is gone with it keeps running from its copy, as when a subscription is
// removed.
func (m *Manager) RemoveConfig(ctx context.Context, subID, configID string) (Config, error) {
	m.mu.Lock()
	removed, err := m.removeConfig(subID, configID)
	m.mu.Unlock()
	if err != nil {
		return Config{}, err
	}
	m.changed(ctx)
	return removed, nil
}

func (m *Manager) removeConfig(subID, configID string) (Config, error) {
	s, err := m.load(subID)
	if err != nil {
		return Config{}, err
	}
	i := slices.IndexFunc(s.Configs, func(c Config) bool { return c.ID == configID })
	if i < 0 {
		return Config{}, fmt.Errorf("config %q: %w", configID, ErrNotFound)
	}
	c := s.Configs[i]
	switch {
	case s.Local():
		s.Configs = slices.Delete(s.Configs, i, i+1)
		return c, m.saveLocal(s)
	case c.Edited():
		return c, m.endEdit(s, i)
	}
	return Config{}, fmt.Errorf("%q is the provider's, which lists it again at every refresh: %w", c.Name, ErrInvalid)
}
