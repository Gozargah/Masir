package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/Gozargah/Masir/apps/masir/internal/ui"
	masird "github.com/Gozargah/Masir/libs/masir-daemon"
)

// The setup file: what `masir export` writes and `masir apply` reads. It names things the
// way the command line does, and holds nothing that only means something on one machine: a
// server is named by its subscription and its name, never by an id.
//
// A section that is missing says nothing about its subject. A section that is there, even
// empty, is the whole of it: what it leaves out is what `apply --prune` removes.

// setupVersion goes up when a file could mean something else to an older masir. An older
// masir refuses a newer version, and a newer one keeps reading the older ones.
const setupVersion = 1

// redacted stands in for a secret that `export --redact` left out.
const redacted = "REDACTED"

// maxSetupSize bounds what apply reads.
const maxSetupSize = 32 << 20

type setupFile struct {
	Version       int                        `json:"version"`
	Settings      map[string]json.RawMessage `json:"settings,omitzero"`
	Subscriptions []setupSub                 `json:"subscriptions,omitzero"`
	Servers       []setupServer              `json:"servers,omitzero"` // the person's own
	Outbounds     []setupItem                `json:"outbounds,omitzero"`
	Inbounds      []setupItem                `json:"inbounds,omitzero"`
	Rules         []setupRule                `json:"rules,omitzero"` // in match order
	Active        *setupRef                  `json:"active,omitempty"`
}

type setupSub struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Interval uint32 `json:"interval,omitempty"` // minutes; 0 follows the subInterval setting
}

// setupServer is one server, as a share link or as Xray JSON. Export writes JSON, which
// holds any server; a link is easier to write by hand.
type setupServer struct {
	Name   string          `json:"name"`
	Link   string          `json:"link,omitempty"`
	Config json.RawMessage `json:"config,omitempty"`
}

type setupItem struct {
	Tag    string          `json:"tag"`
	Config json.RawMessage `json:"config"`
}

type setupRule struct {
	Name  string          `json:"name"`
	Match json.RawMessage `json:"match"`
	// Exactly one of these: proxy, direct, block or outbound:<tag>; or one server.
	Target string    `json:"target,omitempty"`
	Via    *setupRef `json:"via,omitempty"`
	// IfMissing is what a pinned rule does once its server is gone: block (the default), or
	// proxy, the active one.
	IfMissing      string `json:"ifMissing,omitempty"`
	Disabled       bool   `json:"disabled,omitempty"`
	DisabledReason string `json:"disabledReason,omitempty"`
}

// setupRef names a server. Without a subscription it is one of the person's own.
type setupRef struct {
	Subscription string `json:"subscription,omitempty"`
	Server       string `json:"server"`
	// Number tells servers with the same name apart: 2 is the second one in the list.
	Number int `json:"number,omitempty"`
}

func (r setupRef) String() string {
	s := strconv.Quote(r.Server)
	if r.Number > 0 {
		s += fmt.Sprintf(" (number %d)", r.Number)
	}
	if r.Subscription != "" {
		return s + " of " + strconv.Quote(r.Subscription)
	}
	return s + " of your own servers"
}

func (f *setupFile) marshal() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(f)
	return b.Bytes(), err
}

// badSetup is a file apply refuses, with everything that is wrong with it. It changed
// nothing.
func badSetup(problems ...string) error {
	const shown = 20
	if more := len(problems) - shown; more > 0 {
		problems = append(slices.Clone(problems[:shown]), fmt.Sprintf("and %d more", more))
	}
	for i := range problems {
		problems[i] = hideAddresses(problems[i])
	}
	return coded(exitInvalidSetup, &userError{
		headline: "This setup can't be applied.",
		details:  strings.Join(problems, "\n"),
		note:     "Nothing was changed.",
	})
}

// shape is the fields a part of the file may have; nil accepts anything.
type shape struct {
	fields map[string]*shape
	items  *shape // of a list
}

var setupShape = shapeOf(reflect.TypeFor[setupFile]())

func shapeOf(t reflect.Type) *shape {
	switch {
	case t == reflect.TypeFor[json.RawMessage]():
		return nil
	case t.Kind() == reflect.Pointer:
		return shapeOf(t.Elem())
	case t.Kind() == reflect.Slice:
		return &shape{items: shapeOf(t.Elem())}
	case t.Kind() == reflect.Map:
		return &shape{} // its keys are looked at later
	case t.Kind() != reflect.Struct:
		return nil
	}
	s := &shape{fields: map[string]*shape{}}
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		s.fields[name] = shapeOf(f.Type)
	}
	return s
}

// parseSetup reads a setup file. A field it doesn't know is an error: a typing mistake that
// was ignored would leave something out without a word.
func parseSetup(raw []byte) (*setupFile, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, badSetup("The file is empty.")
	}
	if err := json.Unmarshal(raw, new(any)); err != nil {
		return nil, badSetup("It isn't valid JSON: " + jsonMistake(raw, err))
	}
	var head struct {
		Version json.RawMessage `json:"version"`
	}
	if json.Unmarshal(raw, &head) != nil || len(head.Version) == 0 {
		return nil, badSetup(fmt.Sprintf(`It isn't a masir setup: it needs "version": %d at the top.`, setupVersion))
	}
	version, err := strconv.Atoi(string(head.Version))
	switch {
	case err != nil || version < 1:
		return nil, badSetup(fmt.Sprintf(`"version" is a number: %d is the one this masir writes.`, setupVersion))
	case version > setupVersion:
		return nil, coded(exitInvalidSetup, &userError{
			headline: fmt.Sprintf("This setup was written by a newer masir (version %d; this one reads up to %d).", version, setupVersion),
			advice:   advice{"Update masir, then apply it again:", []string{"masir update"}},
			note:     "Nothing was changed.",
		})
	}
	// Version 1 is the only one so far. A later masir turns an older file into its own here.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var problems []string
	if err := checkShape(dec, setupShape, "", &problems); err != nil {
		return nil, badSetup(err.Error())
	}
	if len(problems) > 0 {
		return nil, badSetup(problems...)
	}
	var f setupFile
	if err := json.Unmarshal(raw, &f); err != nil {
		var wrong *json.UnmarshalTypeError
		if errors.As(err, &wrong) {
			kind, _, _ := strings.Cut(wrong.Value, " ") // the rest is the value itself
			return nil, badSetup(fmt.Sprintf("%s has the wrong type: %s.", wrong.Field, kind))
		}
		return nil, badSetup(err.Error())
	}
	return &f, nil
}

// checkShape walks one value and reports the fields s doesn't have, and those set twice, of
// which a decoder would keep only the last.
func checkShape(dec *json.Decoder, s *shape, path string, problems *[]string) error {
	t, err := dec.Token()
	if err != nil {
		return err
	}
	switch t {
	case nil: // it could mean an empty section as well as none
		if s != nil {
			*problems = append(*problems, path+" is null. Leave it out, or give it a value.")
		}
	case json.Delim('{'):
		seen := map[string]bool{}
		for dec.More() {
			t, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := t.(string)
			at := strings.TrimPrefix(path+"."+key, ".")
			var next *shape
			if s != nil && s.fields != nil {
				known := false
				if next, known = s.fields[key]; !known {
					*problems = append(*problems, fmt.Sprintf("%s isn't a field masir knows%s.", at, closest(key, s.fields)))
				}
			}
			if seen[key] {
				*problems = append(*problems, at+" is there twice.")
			}
			seen[key] = true
			if err := checkShape(dec, next, at, problems); err != nil {
				return err
			}
		}
		_, err = dec.Token()
	case json.Delim('['):
		var items *shape
		if s != nil {
			items = s.items
		}
		for i := 0; dec.More(); i++ {
			if err := checkShape(dec, items, fmt.Sprintf("%s[%d]", path, i), problems); err != nil {
				return err
			}
		}
		_, err = dec.Token()
	}
	return err
}

// closest names the field that was probably meant, which often differs only in case.
func closest(key string, fields map[string]*shape) string {
	for name := range fields {
		if normKey(name) == normKey(key) {
			return fmt.Sprintf("; did you mean %q?", name)
		}
	}
	return ""
}

// jsonMistake says where the JSON stops being JSON, without quoting it: a line may hold a
// secret.
func jsonMistake(raw []byte, err error) string {
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		return err.Error()
	}
	at := min(max(int(syntax.Offset), 0), len(raw))
	return fmt.Sprintf("%s, on line %d", syntax.Error(), bytes.Count(raw[:at], []byte("\n"))+1)
}

func readSetup(from string, stdin io.Reader, open func(string) (io.ReadCloser, error)) ([]byte, error) {
	in := stdin
	if from != "-" {
		f, err := open(from)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		in = f
	}
	raw, err := io.ReadAll(io.LimitReader(in, maxSetupSize+1))
	if err == nil && len(raw) > maxSetupSize {
		err = badSetup("It is far larger than a setup can be.")
	}
	return raw, err
}

// setupWant is a setup file with everything in it checked, and read the way the daemon
// keeps it.
type setupWant struct {
	*setupFile
	servers  []masird.SetupServer
	settings map[string]string // by key, as normValue writes them
}

// check looks at everything in the file that can be judged without a daemon. privileged says
// the daemon runs as root.
func (f *setupFile) check(privileged bool) (*setupWant, []string) {
	w := &setupWant{setupFile: f, settings: map[string]string{}}
	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	keys := make([]string, 0, len(f.Settings))
	for key := range f.Settings {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		s, err := findSetting(key)
		if err != nil {
			bad("settings: %s.", capitalize(message(err)))
			continue
		}
		if s.key != key {
			bad("settings: write %s as %q.", key, s.key)
			continue
		}
		v, err := settingText(f.Settings[key])
		if err == nil && v == redacted {
			err = errRedacted
		}
		if err == nil {
			v, err = normValue(s, v)
		}
		if err != nil {
			bad("settings.%s: %s.", key, message(err))
			continue
		}
		w.settings[key] = v
	}

	urls := map[string]string{}
	for i := range f.Subscriptions {
		s := &f.Subscriptions[i]
		s.Name = masird.CleanName(s.Name)
		at := fmt.Sprintf("Subscription %q", s.Name)
		if s.Name == "" {
			at = fmt.Sprintf("Subscription number %d", i+1)
			bad("%s has no name.", at)
		}
		switch {
		case s.URL == redacted:
			bad("%s: %s.", at, errRedacted)
			continue
		case s.URL == "":
			bad("%s has no url.", at)
			continue
		}
		if err := validateURL(s.URL); err != nil {
			bad("%s: its url must start with http:// or https://.", at)
			continue
		}
		u, _ := url.Parse(strings.TrimSpace(s.URL))
		s.URL = u.String() // as the daemon keeps it
		if other, taken := urls[s.URL]; taken {
			bad("%s has the same url as %q.", at, other)
		}
		urls[s.URL] = s.Name
		if s.Interval != 0 {
			if err := validateMinutes(strconv.Itoa(int(s.Interval))); err != nil {
				bad("%s: interval: %s.", at, message(err))
			}
		}
	}

	for i, s := range f.Servers {
		at := fmt.Sprintf("Server %q", s.Name)
		if s.Name == "" {
			at = fmt.Sprintf("Server number %d", i+1)
		}
		text := s.Link
		if len(s.Config) > 0 {
			text = string(s.Config)
		}
		switch {
		case s.Link == redacted || isRedacted(s.Config):
			bad("%s: %s.", at, errRedacted)
			continue
		case (s.Link == "") == (len(s.Config) == 0):
			bad("%s needs a link or a config, and not both.", at)
			continue
		}
		read, err := masird.ReadSetupServer(appCtx, text, s.Name, privileged)
		if err != nil {
			bad("%s: %v.", at, err)
			continue
		}
		w.servers = append(w.servers, read)
	}

	items := func(kind string, list []setupItem) {
		tags := map[string]bool{}
		for i, it := range list {
			switch {
			case it.Tag == "":
				bad("%s number %d has no tag.", kind, i+1)
			case tags[it.Tag]:
				bad("%s %q is there twice.", kind, it.Tag)
			case isRedacted(it.Config):
				bad("%s %q: %s.", kind, it.Tag, errRedacted)
			}
			tags[it.Tag] = true
		}
	}
	items("Outbound", f.Outbounds)
	items("Inbound", f.Inbounds)

	names := map[string]bool{}
	for i, r := range f.Rules {
		at := fmt.Sprintf("Rule %q", r.Name)
		if err := validateRuleName(nil, "")(r.Name); err != nil {
			if r.Name == "" {
				at = fmt.Sprintf("Rule number %d", i+1)
			}
			bad("%s: %s.", at, message(err))
		}
		if names[r.Name] && r.Name != "" {
			bad("%s is there twice.", at)
		}
		names[r.Name] = true
		if _, err := editedMatch(string(r.Match)); err != nil {
			why := message(err)
			if len(r.Match) == 0 {
				why = "it has no match"
			}
			bad("%s: %s.", at, why)
		}
		switch {
		case (r.Target == "") == (r.Via == nil):
			bad("%s needs a target or a via, and not both.", at)
		case r.Via != nil:
			if why := r.Via.problem(); why != "" {
				bad("%s: via %s.", at, why)
			}
		case strings.HasPrefix(r.Target, "config:"):
			bad("%s: a target can't be a server's id, which is another one on every machine. Name the server in via.", at)
		case r.Target != "proxy" && r.Target != "direct" && r.Target != "block" &&
			(!strings.HasPrefix(r.Target, "outbound:") || r.Target == "outbound:"):
			bad("%s: target is proxy, direct, block or outbound:<tag>.", at)
		}
		switch {
		case r.IfMissing != "" && r.IfMissing != "block" && r.IfMissing != "proxy":
			bad("%s: ifMissing is block or proxy.", at)
		case r.IfMissing != "" && r.Via == nil:
			bad("%s: ifMissing is for a rule with a via.", at)
		}
		if r.DisabledReason != "" && !r.Disabled {
			bad("%s has a disabledReason, but it isn't disabled.", at)
		}
	}
	if f.Active != nil {
		if why := f.Active.problem(); why != "" {
			bad("active %s.", why)
		}
	}
	return w, problems
}

func (r setupRef) problem() string {
	switch {
	case r.Server == "":
		return "names no server"
	case r.Number < 0:
		return "has a number below 1"
	}
	return ""
}

var errRedacted = errors.New("its secret was left out by `masir export --redact`; put it back, or remove this entry")

func isRedacted(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == strconv.Quote(redacted)
}

// settingText reads a setting's JSON value as what would be typed for it.
func settingText(raw json.RawMessage) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return "", err
	}
	switch v := v.(type) {
	case string:
		return v, nil
	case bool:
		return strconv.FormatBool(v), nil
	case json.Number:
		return v.String(), nil
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			s, ok := x.(string)
			if !ok {
				return "", fail("a list holds only text")
			}
			parts[i] = s
		}
		return strings.Join(parts, ","), nil
	}
	return "", fail("it can't be empty or an object")
}

// sameJSON reports whether two documents hold the same values, however they are written.
func sameJSON(a, b []byte) bool {
	return bytes.Equal(canonicalJSON(a), canonicalJSON(b))
}

func canonicalJSON(raw []byte) []byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return raw
	}
	out, err := json.Marshal(v) // map keys come out sorted
	if err != nil {
		return raw
	}
	return out
}

// withoutTag drops the tag from an inbound's or outbound's JSON: the item has its own.
func withoutTag(raw []byte) json.RawMessage {
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil || o == nil {
		return raw
	}
	delete(o, "tag")
	out, err := json.Marshal(o)
	if err != nil {
		return raw
	}
	return out
}

func quoted(name string) string { return strconv.Quote(ui.Visual(name)) }
