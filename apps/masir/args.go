package main

import (
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// flagSpec declares a flag: its name and optional one-letter alias ("proxy", "p").
// Bool flags take no value; many flags may be repeated and are comma-split.
type flagSpec struct {
	names []string
	bool  bool
	def   bool // a bool flag's default
	many  bool
	help  string
}

// setOrder records the order in which boolean flags were set on a FlagSet so a
// --no-x/x pair takes the last flag on the command line, not alphabetical order.
type setOrder struct {
	mu   sync.Mutex
	seen []string
}

func (o *setOrder) record(name string) {
	o.mu.Lock()
	o.seen = append(o.seen, name)
	o.mu.Unlock()
}

func (o *setOrder) snapshot() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.seen...)
}

var flagSetOrders sync.Map // *pflag.FlagSet -> *setOrder

func orderFor(fs *pflag.FlagSet) *setOrder {
	if v, ok := flagSetOrders.Load(fs); ok {
		return v.(*setOrder)
	}
	o := &setOrder{}
	actual, _ := flagSetOrders.LoadOrStore(fs, o)
	return actual.(*setOrder)
}

// recordedBool is pflag's bool value (same String/Type/NoOptDefVal behavior) that
// also records each Set call for argument-order resolution.
type recordedBool struct {
	p    *bool
	name string
	log  *setOrder
}

func (b *recordedBool) Set(s string) error {
	v, err := strconv.ParseBool(s)
	if err != nil {
		return err
	}
	*b.p = v
	b.log.record(b.name)
	return nil
}
func (b *recordedBool) String() string   { return strconv.FormatBool(*b.p) }
func (b *recordedBool) Type() string     { return "bool" }
func (b *recordedBool) IsBoolFlag() bool { return true }

func addFlags(c *cobra.Command, specs []flagSpec) {
	for _, s := range specs {
		long, short := s.names[0], ""
		if len(s.names) > 1 {
			short = s.names[1]
		}
		switch {
		case s.bool:
			v := s.def
			f := c.Flags().VarPF(&recordedBool{p: &v, name: long, log: orderFor(c.Flags())}, long, short, s.help)
			f.NoOptDefVal = "true"
		case s.many:
			c.Flags().VarP(&listFlag{}, long, short, s.help)
		default:
			c.Flags().StringP(long, short, "", s.help)
		}
	}
}

// args are a command's parsed arguments, in the shape the commands read.
type args struct {
	pos   []string
	flags map[string][]string // only the flags that were given
}

// argsFrom collects what cobra parsed. A --no-x flag reads as x=false, and when
// both --x and --no-x appear, the last one on the command line wins.
func argsFrom(cmd *cobra.Command, pos []string) args {
	a := args{pos: pos, flags: map[string][]string{}}
	fs := cmd.Flags()
	handled := map[string]bool{}
	for _, name := range orderFor(fs).snapshot() {
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		handled[name] = true
		if base, ok := strings.CutPrefix(name, "no-"); ok && f.Value.Type() == "bool" {
			if f.Value.String() == "true" {
				a.flags[base] = []string{"false"}
			}
			continue
		}
		a.flags[name] = []string{f.Value.String()}
	}
	fs.Visit(func(f *pflag.Flag) {
		if handled[f.Name] {
			return
		}
		if base, ok := strings.CutPrefix(f.Name, "no-"); ok && f.Value.Type() == "bool" {
			if f.Value.String() == "true" {
				a.flags[base] = []string{"false"}
			}
			return
		}
		if l, ok := f.Value.(*listFlag); ok {
			a.flags[f.Name] = l.GetSlice()
			return
		}
		a.flags[f.Name] = []string{f.Value.String()}
	})
	return a
}

func (a args) has(name string) bool { _, ok := a.flags[name]; return ok }

func (a args) str(name string) string {
	v := a.flags[name]
	if len(v) == 0 {
		return ""
	}
	return v[len(v)-1]
}

// boolean returns the flag's value, or def when it wasn't given.
func (a args) boolean(name string, def bool) bool {
	v, ok := a.flags[name]
	if !ok {
		return def
	}
	return v[len(v)-1] != "false"
}

// list joins repeated flags and splits each on commas.
func (a args) list(name string) []string {
	var out []string
	for _, v := range a.flags[name] {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func (a args) arg(i int) string {
	if i < len(a.pos) {
		return a.pos[i]
	}
	return ""
}

// listFlag is a repeatable string flag. It names its type "list" in help, where
// pflag's own StringArray would show "stringArray".
type listFlag []string

func (l *listFlag) String() string              { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error          { *l = append(*l, v); return nil }
func (l *listFlag) Type() string                { return "list" }
func (l *listFlag) GetSlice() []string          { return append([]string(nil), *l...) }
func (l *listFlag) Append(v string) error       { return l.Set(v) }
func (l *listFlag) Replace(vals []string) error { *l = append(listFlag(nil), vals...); return nil }
