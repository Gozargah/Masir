// Package setupfile is the setup file: what `masir export` writes and `masir apply` hands
// to the daemon. It names things the way the command line does, and holds nothing that only
// means something on one machine: a server is named by its subscription and its name, never
// by an id.
//
// A section that is missing says nothing about its subject. A section that is there, even
// empty, is the whole of it: what it leaves out is what `apply --prune` removes.
package setupfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// Version goes up when a file could mean something else to an older masir. An older masir
// refuses a newer version, and a newer one keeps reading the older ones.
const Version = 1

// Redacted stands in for a secret that was left out.
const Redacted = "REDACTED"

// PublicDNS is the default dohDns, which says nothing about whoever uses it.
const PublicDNS = "https://1.1.1.1/dns-query"

// MaxSize bounds a file. It leaves room for the rest of the request in what the daemon
// accepts.
const MaxSize = 15 << 20

type File struct {
	Version       int                        `json:"version"`
	Settings      map[string]json.RawMessage `json:"settings,omitzero"`
	Subscriptions []Subscription             `json:"subscriptions,omitzero"`
	Servers       []Server                   `json:"servers,omitzero"` // the person's own
	Outbounds     []Item                     `json:"outbounds,omitzero"`
	Inbounds      []Item                     `json:"inbounds,omitzero"`
	Rules         []Rule                     `json:"rules,omitzero"` // in match order
	Active        *Ref                       `json:"active,omitempty"`
}

type Subscription struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Interval uint32 `json:"interval,omitempty"` // minutes; 0 follows the subInterval setting
}

// Server is one server, as a share link or as Xray JSON. Export writes JSON, which holds
// any server; a link is easier to write by hand.
type Server struct {
	Name   string          `json:"name"`
	Link   string          `json:"link,omitempty"`
	Config json.RawMessage `json:"config,omitempty"`
}

type Item struct {
	Tag    string          `json:"tag"`
	Config json.RawMessage `json:"config"`
}

type Rule struct {
	Name  string          `json:"name"`
	Match json.RawMessage `json:"match"`
	// Exactly one of these: proxy, direct, block or outbound:<tag>; or one server.
	Target string `json:"target,omitempty"`
	Via    *Ref   `json:"via,omitempty"`
	// IfMissing is what a pinned rule does once its server is gone: block (the default), or
	// proxy, the active one.
	IfMissing      string `json:"ifMissing,omitempty"`
	Disabled       bool   `json:"disabled,omitempty"`
	DisabledReason string `json:"disabledReason,omitempty"`
}

// Ref names a server. Without a subscription it is one of the person's own.
type Ref struct {
	Subscription string `json:"subscription,omitempty"`
	Server       string `json:"server"`
	// Number tells servers with the same name apart: 2 is the second one in the provider's
	// list, whatever order the person gave it here.
	Number int `json:"number,omitempty"`
}

func (r Ref) String() string {
	s := strconv.Quote(r.Server)
	if r.Number > 0 {
		s += fmt.Sprintf(" (number %d)", r.Number)
	}
	if r.Subscription != "" {
		return s + " of " + strconv.Quote(r.Subscription)
	}
	return s + " of your own servers"
}

// Marshal is the file as it is written.
func (f *File) Marshal() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(f)
	return b.Bytes(), err
}

// HasSecrets reports whether the file holds anything that lets others use what is in it.
func (f *File) HasSecrets() bool {
	return len(f.Subscriptions)+len(f.Servers)+len(f.Outbounds)+len(f.Inbounds) > 0
}

// Redact replaces every secret: what a server needs to be used, and the address of a
// subscription, whose path is its key. A DNS server's address can name the account too, so
// only the default one stays.
func (f *File) Redact() {
	hidden := json.RawMessage(strconv.Quote(Redacted))
	for i := range f.Subscriptions {
		f.Subscriptions[i].URL = Redacted
	}
	for i := range f.Servers {
		f.Servers[i].Config = hidden
	}
	for i := range f.Outbounds {
		f.Outbounds[i].Config = hidden
	}
	for i := range f.Inbounds {
		f.Inbounds[i].Config = hidden
	}
	if v, ok := f.Settings["dohDns"]; ok && string(v) != strconv.Quote(PublicDNS) {
		f.Settings["dohDns"] = hidden
	}
}

// IsRedacted reports whether raw is a secret that was left out.
func IsRedacted(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == strconv.Quote(Redacted)
}

// Problems is everything that is wrong with a file.
type Problems []string

func (p Problems) Error() string { return strings.Join(p, "\n") }

// Parse reads a file. A field it doesn't know is an error: a typing mistake that was
// ignored would leave something out without a word. Its errors are Problems.
func Parse(raw []byte) (*File, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, Problems{"The file is empty."}
	}
	if err := json.Unmarshal(raw, new(any)); err != nil {
		return nil, Problems{"It isn't valid JSON: " + mistake(raw, err)}
	}
	var head struct {
		Version json.RawMessage `json:"version"`
	}
	if json.Unmarshal(raw, &head) != nil || len(head.Version) == 0 {
		return nil, Problems{fmt.Sprintf(`It isn't a masir setup: it needs "version": %d at the top.`, Version)}
	}
	version, err := strconv.Atoi(string(head.Version))
	switch {
	case err != nil || version < 1:
		return nil, Problems{fmt.Sprintf(`"version" is a number: %d is the one this masir writes.`, Version)}
	case version > Version:
		return nil, Problems{fmt.Sprintf("It was written by a newer masir (version %d; this one reads up to %d). Update masir with `masir update`, then apply it again.", version, Version)}
	}
	// Version 1 is the only one so far. A later masir turns an older file into its own here.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var problems Problems
	if err := checkShape(dec, fileShape, "", &problems); err != nil {
		return nil, Problems{err.Error()}
	}
	if len(problems) > 0 {
		return nil, problems
	}
	var f File
	if err := json.Unmarshal(raw, &f); err != nil {
		var wrong *json.UnmarshalTypeError
		if errors.As(err, &wrong) {
			kind, _, _ := strings.Cut(wrong.Value, " ") // the rest is the value itself
			return nil, Problems{fmt.Sprintf("%s has the wrong type: %s.", wrong.Field, kind)}
		}
		return nil, Problems{err.Error()}
	}
	return &f, nil
}

// shape is the fields a part of the file may have; nil accepts anything.
type shape struct {
	fields map[string]*shape
	items  *shape // of a list
}

var fileShape = shapeOf(reflect.TypeFor[File]())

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

// checkShape walks one value and reports the fields s doesn't have, and those set twice, of
// which a decoder would keep only the last.
func checkShape(dec *json.Decoder, s *shape, path string, problems *Problems) error {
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
		if strings.EqualFold(strings.NewReplacer("-", "", "_", "").Replace(key), name) {
			return fmt.Sprintf("; did you mean %q?", name)
		}
	}
	return ""
}

// mistake says where the JSON stops being JSON, without quoting it: a line may hold a
// secret.
func mistake(raw []byte, err error) string {
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		return err.Error()
	}
	at := min(max(int(syntax.Offset), 0), len(raw))
	return fmt.Sprintf("%s, on line %d", syntax.Error(), bytes.Count(raw[:at], []byte("\n"))+1)
}

// Source is a list of servers a Ref can name: a subscription, or the person's own.
type Source struct {
	ID, Name string
	Own      bool
	Servers  []Entry
}

// Entry is a server. EditedFrom is set for a person's version of a provider's server, which no
// other machine has: it is the ID of the provider's.
type Entry struct{ ID, Name, EditedFrom string }

// Describe names a server in a way that means the same on another machine. It finds it as
// the daemon does for a pinned rule: by its id, or else the provider's first one called
// name, which is what it was called when it was chosen. ok is false for one that is gone:
// its name is all that is left, and of a subscription that was removed only the id. One that
// the person edited is described as the provider's version of it.
func Describe(sources []Source, subID, serverID, name string) (ref Ref, ok bool) {
	ref = Ref{Subscription: subID, Server: name}
	at := slices.IndexFunc(sources, func(s Source) bool { return s.ID == subID })
	if at < 0 {
		return ref, false
	}
	from := sources[at]
	ref.Subscription = from.Name
	if from.Own {
		ref.Subscription = ""
	}
	i := slices.IndexFunc(from.Servers, func(e Entry) bool { return e.ID == serverID })
	if i >= 0 && from.Servers[i].EditedFrom != "" {
		edited := from.Servers[i]
		if i = slices.IndexFunc(from.Servers, func(e Entry) bool { return e.ID == edited.EditedFrom }); i < 0 {
			ref.Server = edited.Name // the provider has dropped it
			return ref, false
		}
	}
	if i < 0 && !from.Own && name != "" {
		i = slices.IndexFunc(from.Servers, func(e Entry) bool { return e.Name == name && e.EditedFrom == "" })
	}
	if i < 0 {
		return ref, false
	}
	ref.Server = from.Servers[i].Name
	n, number := 0, 0 // across subscriptions that share the name, as a Ref is read
	for j, s := range sources {
		if s.Own != from.Own || (!s.Own && s.Name != from.Name) {
			continue
		}
		for k, e := range s.Servers {
			if e.Name != ref.Server || e.EditedFrom != "" {
				continue
			}
			if n++; j == at && k == i {
				number = n
			}
		}
	}
	if n > 1 {
		ref.Number = number
	}
	return ref, true
}
