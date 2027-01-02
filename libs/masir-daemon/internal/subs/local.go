package subs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
)

// LocalID is the one subscription that holds the user's own servers. A fixed ID keeps
// the list unique and recognizable after an older daemon has rewritten its file, and
// keeps rules pinned to it valid when the list is emptied and filled again.
const LocalID = "00000000000010ca"

const localName = "My Servers"

var errLocalSubscription = fmt.Errorf("%s has no subscription URL to update: %w", localName, ErrInvalid)

// Local reports whether s is the user's own list rather than a provider's.
func (s *Subscription) Local() bool { return s.ID == LocalID }

// ParseLocal reads every server in an Xray JSON document or a list of share links. Each
// result stands alone: its SourceJSON describes that server and no other, and a link's is
// the outbound it stands for. skipped counts entries Xray can't use.
func ParseLocal(ctx context.Context, raw []byte) (configs []Config, skipped int, err error) {
	raw = trimJSON(raw)
	entries := []json.RawMessage{raw}
	switch {
	case bytes.HasPrefix(raw, []byte("[")):
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, 0, invalidJSON(raw)
		}
	case !bytes.HasPrefix(raw, []byte("{")):
		if entries, skipped, err = outboundsFromLinks(ctx, string(raw)); err != nil {
			return nil, skipped, err
		}
	}
	seen := map[string]bool{}
	var firstErr error
	var dropped skipList // servers inside a document that parse can't use
	skip := func(err error) {
		skipped++
		if firstErr == nil {
			firstErr = err
		}
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, skipped, err
		}
		named, err := parseJSONObject(entry, &dropped)
		if err != nil {
			if len(entries) == 1 && !json.Valid(entry) {
				err = invalidJSON(entry)
			}
			skip(err)
			continue
		}
		for _, n := range named {
			c, err := newConfig(n)
			if err == nil {
				c, err = standalone(c)
			}
			if err != nil {
				skip(err)
				continue
			}
			if id := c.ContentID(); !seen[id] {
				seen[id] = true
				configs = append(configs, c)
			}
		}
	}
	skipped += dropped.count
	if len(configs) == 0 {
		if firstErr == nil {
			firstErr = dropped.first()
		}
		if firstErr == nil {
			firstErr = errors.New("the JSON has no servers")
		}
		return nil, skipped, asInvalid(firstErr)
	}
	return configs, skipped, nil
}

// parseEdited reads a document that must describe exactly one server, and keeps it
// whole, so the person finds what they wrote when they open it again.
func parseEdited(raw []byte) (Config, error) {
	raw = trimJSON(raw)
	if !json.Valid(raw) {
		return Config{}, invalidJSON(raw)
	}
	if !bytes.HasPrefix(raw, []byte("{")) {
		return Config{}, fmt.Errorf("the JSON must be one server's object: %w", ErrInvalid)
	}
	var dropped skipList
	named, err := parseJSONObject(raw, &dropped)
	if err == nil && len(named) == 0 {
		err = dropped.first()
	}
	if err != nil {
		return Config{}, asInvalid(err)
	}
	if len(named) != 1 {
		return Config{}, fmt.Errorf("the JSON must describe one server, but it has %d (add \"remarks\" to keep several outbounds as one server): %w", len(named), ErrInvalid)
	}
	c, err := newConfig(named[0])
	if err != nil {
		return Config{}, asInvalid(err)
	}
	c.SourceJSON, c.SourceRef = bytes.Clone(raw), ""
	return c, nil
}

func trimJSON(raw []byte) []byte {
	return bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(raw), []byte("\xef\xbb\xbf")))
}

// invalidJSON explains a syntax error to the person who wrote raw: which line, and what
// is wrong there.
func invalidJSON(raw []byte) error {
	err := json.Unmarshal(raw, new(any))
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		return fmt.Errorf("invalid JSON: %v: %w", err, ErrInvalid)
	}
	msg := syntax.Error()
	at := min(max(int(syntax.Offset)-1, 0), len(raw)) // the character it stopped at
	for at > 0 && at < len(raw) && !utf8.RuneStart(raw[at]) {
		at--
	}
	found := ""
	if r, _ := utf8.DecodeRune(raw[at:]); r != utf8.RuneError && unicode.IsPrint(r) {
		found = string(r)
	}
	has := func(part string) bool { return strings.Contains(msg, part) }
	var why string
	switch {
	case has("unexpected end"):
		return fmt.Errorf("the JSON is incomplete: a closing quote or bracket is missing at the end: %w", ErrInvalid)
	case found == "/" || found == "#":
		why = "comments aren't allowed in JSON"
	case (found == "}" || found == "]") && (has("beginning of object key") || has("beginning of value")):
		why = "there is an extra comma, or a missing value, before " + found
	case has("beginning of object key"):
		why = fmt.Sprintf("a name in double quotes was expected, not %s", cmp.Or(found, "this character"))
	case has("beginning of value"):
		why = fmt.Sprintf("a value was expected, not %s (text needs double quotes)", cmp.Or(found, "this character"))
	case has("after object key:value") || has("after array element"):
		why = "a comma or a closing bracket is missing"
		if found != "" {
			why += " before " + found
		}
	case has("after object key"):
		why = "a colon is missing after a name"
	case has("after top-level value"):
		why = "there is extra text after the end of the JSON"
	case has("in string"):
		why = "a text has a line break or an invalid \\ in it, or its closing quote is missing"
	default:
		why = msg
	}
	where := "the JSON has a mistake"
	if bytes.ContainsRune(raw, '\n') {
		where += fmt.Sprintf(" on line %d", bytes.Count(raw[:at], []byte("\n"))+1)
	}
	return fmt.Errorf("%s: %s: %w", where, why, ErrInvalid)
}

func asInvalid(err error) error {
	if errors.Is(err, ErrInvalid) {
		return err
	}
	return fmt.Errorf("%v: %w", err, ErrInvalid)
}

// standalone gives c a SourceJSON that describes it alone. A provider may put many
// servers in one document, or c may have been saved before documents were kept; those
// get a new document built from what c runs.
func standalone(c Config) (Config, error) {
	if len(c.SourceJSON) > 0 {
		if own, err := parseEdited(c.SourceJSON); err == nil && own.ContentID() == c.ContentID() {
			c.SourceRef = ""
			return c, nil
		}
	}
	doc, err := buildSource(c)
	if err != nil {
		return Config{}, err
	}
	own, err := parseEdited(doc)
	if err != nil {
		return Config{}, fmt.Errorf("copy %q: %w", c.Name, err)
	}
	own.Name, own.Warning = c.Name, c.Warning
	return own, nil
}

func buildSource(c Config) ([]byte, error) {
	name, err := json.Marshal(c.Name)
	if err != nil {
		return nil, err
	}
	if c.Profile == nil {
		var o map[string]json.RawMessage
		if err := json.Unmarshal(c.Outbound, &o); err != nil {
			return nil, err
		}
		o["tag"] = name
		return json.Marshal(o)
	}
	p := c.Profile
	doc := make(map[string]json.RawMessage, len(p.Base)+6)
	for key, raw := range p.Base {
		doc[key] = raw
	}
	doc["remarks"] = name
	outbounds := p.Outbounds
	if len(p.Base) == 0 && string(p.Routing) == "{}" {
		// A server and the ones it connects through. The first is the server, but a
		// full config calls the outbound tagged "proxy" its main one.
		if outbounds, err = leadWithFirst(outbounds); err != nil {
			return nil, err
		}
	} else {
		doc["routing"] = p.Routing
	}
	if doc["outbounds"], err = json.Marshal(outbounds); err != nil {
		return nil, err
	}
	if len(p.Observatory) > 0 {
		doc["observatory"] = p.Observatory
	}
	if len(p.BurstObservatory) > 0 {
		doc["burstObservatory"] = p.BurstObservatory
	}
	if len(p.Ingress) > 0 {
		if doc["inbounds"], err = json.Marshal(p.Ingress); err != nil {
			return nil, err
		}
	}
	return json.Marshal(doc)
}

// leadWithFirst renames a later outbound tagged "proxy", and the references to it, so
// the first outbound is the one a full config presents as the server.
func leadWithFirst(outbounds []json.RawMessage) ([]json.RawMessage, error) {
	objects := make([]map[string]json.RawMessage, len(outbounds))
	tags := make(map[string]bool, len(outbounds))
	clash := false
	for i, raw := range outbounds {
		if err := json.Unmarshal(raw, &objects[i]); err != nil {
			return nil, err
		}
		tag := str(objects[i]["tag"])
		tags[tag] = true
		clash = clash || (i > 0 && tag == "proxy")
	}
	if !clash {
		return outbounds, nil
	}
	renamed := "proxy-chain"
	for n := 2; tags[renamed]; n++ {
		renamed = fmt.Sprintf("proxy-chain-%d", n)
	}
	out := make([]json.RawMessage, len(outbounds))
	for i, o := range objects {
		if str(o["tag"]) == "proxy" {
			o["tag"], _ = json.Marshal(renamed)
		}
		for key, stream := range o {
			if !strings.EqualFold(key, "streamSettings") {
				continue
			}
			next, err := RewriteDialers(stream, func(tag string) (string, error) {
				if tag == "proxy" {
					return renamed, nil
				}
				return tag, nil
			})
			if err != nil {
				return nil, err
			}
			o[key] = next
		}
		raw, err := json.Marshal(o)
		if err != nil {
			return nil, err
		}
		out[i] = raw
	}
	return out, nil
}

// sourceName is the name a one-server document gives itself, if any.
func sourceName(raw json.RawMessage) string {
	named, err := parseJSONObject(raw, new(skipList))
	if err != nil || len(named) != 1 {
		return ""
	}
	if named[0].name != "" {
		return CleanText(named[0].name)
	}
	return CleanText(str(named[0].raw["tag"]))
}

// withSourceName writes c's name into its document, so the JSON a person opens calls the
// server what the list does. Only the name changes: the rest stays as it was written.
func withSourceName(c Config) Config {
	now := sourceName(c.SourceJSON)
	if len(c.SourceJSON) == 0 || now == c.Name || (now == "" && c.Name == fallbackName(c)) {
		return c
	}
	name, err := json.Marshal(c.Name)
	if err != nil {
		return c
	}
	doc, err := renameDocument(c.SourceJSON, name)
	if err != nil {
		return c
	}
	// The new name must not change what the document describes.
	if own, err := parseEdited(doc); err == nil && own.ContentID() == c.ContentID() && sourceName(doc) == c.Name {
		c.SourceJSON, c.SourceRef = doc, ""
	}
	return c
}

// renameDocument sets the name where the document keeps it: an outbound's tag, or a full
// config's remarks. A plain list with one server is named by that server's tag.
func renameDocument(doc, name []byte) ([]byte, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(doc, &obj); err != nil {
		return nil, err
	}
	if _, ok := obj["protocol"]; ok {
		return setKey(doc, "tag", name)
	}
	full, err := setKey(doc, "remarks", name)
	if err != nil {
		return nil, err
	}
	before, err := parseEdited(doc)
	if err != nil {
		return nil, err
	}
	if after, err := parseEdited(full); err == nil && after.ContentID() == before.ContentID() {
		return full, nil
	}
	var outbounds []json.RawMessage
	if err := json.Unmarshal(obj["outbounds"], &outbounds); err != nil {
		return nil, err
	}
	for i, raw := range outbounds {
		var o map[string]json.RawMessage
		if err := json.Unmarshal(raw, &o); err != nil {
			return nil, err
		}
		if utilityProtocols[str(o["protocol"])] {
			continue
		}
		if outbounds[i], err = setKey(raw, "tag", name); err != nil {
			return nil, err
		}
		break
	}
	list, err := json.Marshal(outbounds)
	if err != nil {
		return nil, err
	}
	return setKey(doc, "outbounds", list)
}

// setKey replaces the value of a key of the object doc, or adds the key first, and leaves
// every other byte alone: decoding and encoding it would reorder what the person wrote.
func setKey(doc []byte, key string, value []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("not a JSON object: %w", ErrInvalid)
	}
	open := int(dec.InputOffset())
	var out []byte
	last := 0
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var old json.RawMessage
		if err := dec.Decode(&old); err != nil {
			return nil, err
		}
		// Xray reads "Remarks" as "remarks", so any spelling is the same key.
		if k, _ := t.(string); strings.EqualFold(k, key) {
			end := int(dec.InputOffset())
			out = append(append(out, doc[last:end-len(old)]...), value...)
			last = end
		}
	}
	if last > 0 {
		return append(out, doc[last:]...), nil
	}
	quoted, err := json.Marshal(key)
	if err != nil {
		return nil, err
	}
	added := slices.Concat(quoted, []byte(":"), value)
	if len(bytes.TrimSpace(doc[open:])) > 1 {
		added = append(added, ',')
	}
	return slices.Concat(doc[:open], added, doc[open:]), nil
}

// loadLocal expects m.mu to be held. A list that exists but can't be read is an error:
// starting a new one would overwrite servers nothing else has a copy of.
func (m *Manager) loadLocal() (*Subscription, error) {
	s, err := m.load(LocalID)
	if errors.Is(err, ErrNotFound) {
		now := m.now()
		return &Subscription{ID: LocalID, Name: localName, CreatedAt: now, UpdatedAt: now}, nil
	}
	return s, err
}

// saveLocal expects m.mu to be held. An empty list has no file.
func (m *Manager) saveLocal(s *Subscription) error {
	if len(s.Configs) == 0 {
		delete(m.subCache, LocalID)
		if err := userfs.Remove(m.path(LocalID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		m.forgetOrder(LocalID)
		return nil
	}
	s.UpdatedAt, s.LastError = m.now(), ""
	s.revision++
	return m.save(s)
}

// AddLocal saves configs as the user's own servers, each under a new permanent ID. They
// go first, where the person who just added them sees them.
func (m *Manager) AddLocal(configs []Config) ([]Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.loadLocal()
	if err != nil {
		return nil, err
	}
	added := slices.Clone(configs)
	for i := range added {
		added[i] = withSourceName(added[i])
		added[i].ID, added[i].Latency = newID(), nil
	}
	s.Configs = slices.Concat(added, s.Configs)
	if err := m.saveLocal(s); err != nil {
		return nil, err
	}
	return added, nil
}

// Duplicate returns a standalone, unsaved copy of a server for AddLocal.
func (m *Manager) Duplicate(subID, configID, name string) (Config, error) {
	c, err := m.Config(subID, configID)
	if err != nil {
		return Config{}, err
	}
	if c, err = standalone(c); err != nil {
		return Config{}, asInvalid(err)
	}
	if name = CleanText(name); name == "" {
		m.mu.Lock()
		s, err := m.loadLocal()
		m.mu.Unlock()
		if err != nil {
			return Config{}, err
		}
		name = copyName(c.Name, s.Configs)
	}
	c.Name = name
	return c, nil
}

var copySuffix = regexp.MustCompile(` copy( \d+)?$`)

func copyName(name string, taken []Config) string {
	base := copySuffix.ReplaceAllString(name, "") + " copy"
	name = base
	for n := 2; slices.ContainsFunc(taken, func(c Config) bool { return c.Name == name }); n++ {
		name = fmt.Sprintf("%s %d", base, n)
	}
	return name
}

// EditLocal works out a changed local server without saving it. It returns the server
// as it is now too, so the caller can put it back.
func (m *Manager) EditLocal(configID string, name *string, raw []byte, expectedContentID string) (prev, next Config, err error) {
	if prev, err = m.Config(LocalID, configID); err != nil {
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
	return prev, withSourceName(next), nil
}

// ReplaceLocal saves c over the local server with its ID.
func (m *Manager) ReplaceLocal(c Config) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.load(LocalID)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(s.Configs, func(old Config) bool { return old.ID == c.ID })
	if i < 0 {
		return fmt.Errorf("config %q: %w", c.ID, ErrNotFound)
	}
	s.Configs[i] = c
	return m.saveLocal(s)
}

// RemoveLocal deletes one of the user's servers. If it is selected it keeps running from
// its copy, as when a subscription is removed.
func (m *Manager) RemoveLocal(ctx context.Context, configID string) (Config, error) {
	m.mu.Lock()
	s, err := m.load(LocalID)
	if err != nil {
		m.mu.Unlock()
		return Config{}, err
	}
	i := slices.IndexFunc(s.Configs, func(c Config) bool { return c.ID == configID })
	if i < 0 {
		m.mu.Unlock()
		return Config{}, fmt.Errorf("config %q: %w", configID, ErrNotFound)
	}
	removed := s.Configs[i]
	s.Configs = slices.Delete(s.Configs, i, i+1)
	err = m.saveLocal(s)
	m.mu.Unlock()
	if err != nil {
		return Config{}, err
	}
	m.changed(ctx)
	return removed, nil
}
