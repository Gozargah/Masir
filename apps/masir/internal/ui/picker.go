package ui

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/orochaa/go-clack/prompts/symbols"
	"golang.org/x/term"
)

type PickItem struct {
	Value  string
	Label  string
	Hint   string // static text after the label, styled by the caller
	Search string // more text the filter matches, beside the label
	Opaque bool   // the value is an internal id: the filter must not match it
	Suffix string // shown after the label; SetSuffix can change it live
}

// PickSource is a long list searched as the user types. Load runs once, in the
// background, on the first keystroke; matches show in their own group.
type PickSource struct {
	Label string
	Load  func() ([]PickItem, error)
	Limit int // most matches shown; 0 means 30
}

type PickKey struct {
	Key  rune
	Help string             // shown in the help line, e.g. "l retest"
	Run  func(value string) // the item under the cursor, or "" when there is none
}

type PickGroup struct {
	Label string // empty: no header
	Hint  string
	Items []PickItem
}

type PickParams struct {
	Context  context.Context
	Message  string
	Groups   []PickGroup
	Initial  []string // preselected (multi), or where the cursor starts (single)
	Multi    bool
	Required bool // multi: refuse an empty selection

	// AddCustom lets the user type values that aren't listed; Validate checks them.
	AddCustom   bool
	CustomLabel string
	Validate    func(string) error

	// OnVisible gets the values on screen whenever they change. It runs on the picker's
	// loop, so it must hand slow work (like latency probes) to a goroutine.
	OnVisible func(values []string)

	// More offers items beyond Groups once the user types, loaded lazily: the geo files'
	// full category lists, say.
	More *PickSource

	// Keys are single-letter shortcuts acting on the item under the cursor. A picker
	// with keys filters only after "/", so typing a letter never collides with them.
	Keys []PickKey
}

// Picker is a filterable, grouped list whose rows can update live (latency results).
type Picker struct {
	p         PickParams
	selected  map[string]bool
	order     []string // selection order, for the summary
	custom    []PickItem
	groupIdx  [][]indexedItem // pre-indexed search fields for p.Groups
	customIdx []indexedItem   // pre-indexed search fields for custom
	listedSet map[string]bool // static Values from p.Groups
	filter    []rune
	more      moreState
	typing    bool // in a picker with Keys: "/" was pressed, letters now filter
	cursor    int
	offset    int
	errMsg    string
	frame     int
	drawn     drawn

	mu      sync.Mutex
	suffix  map[string]string
	pending map[string]bool
	dirty   bool

	lastVisible string

	cachedRows []row
	rowsDirty  bool
}

type indexedItem struct {
	item    PickItem
	spaced  string // normalized "label search value" with single spaces
	compact string // spaced without spaces
	label   string // normalized label
	value   string // normalized value
}

func indexPickItem(it PickItem) indexedItem {
	labelWords := words(it.Label)
	label := strings.Join(labelWords, " ")
	valueWords := words(it.Value)
	value := strings.Join(valueWords, " ")
	allWords := make([]string, 0, len(labelWords)+len(valueWords)+4)
	allWords = append(allWords, labelWords...)
	if it.Search != "" {
		allWords = append(allWords, words(it.Search)...)
	}
	if !it.Opaque {
		allWords = append(allWords, valueWords...)
	}
	return indexedItem{
		item:    it,
		spaced:  strings.Join(allWords, " "),
		compact: strings.Join(allWords, ""),
		label:   label,
		value:   value,
	}
}

func NewPicker(p PickParams) *Picker {
	pk := &Picker{
		p:         p,
		selected:  map[string]bool{},
		listedSet: make(map[string]bool),
		groupIdx:  make([][]indexedItem, len(p.Groups)),
		suffix:    map[string]string{},
		pending:   map[string]bool{},
		rowsDirty: true,
	}
	for gi, g := range p.Groups {
		idx := make([]indexedItem, len(g.Items))
		for ii, it := range g.Items {
			pk.listedSet[it.Value] = true
			idx[ii] = indexPickItem(it)
		}
		pk.groupIdx[gi] = idx
	}
	if p.Multi {
		for _, v := range p.Initial {
			pk.selected[v] = true
			pk.order = append(pk.order, v)
			if !pk.listedSet[v] { // a value typed earlier: keep it visible so it can be unselected
				it := PickItem{Value: v, Label: v}
				pk.custom = append(pk.custom, it)
				pk.customIdx = append(pk.customIdx, indexPickItem(it))
			}
		}
	}
	if p.CustomLabel == "" {
		pk.p.CustomLabel = "Your values"
	}
	return pk
}

// SetSuffix updates a row's suffix; pending shows a spinner instead. Safe from any goroutine.
func (pk *Picker) SetSuffix(value, suffix string, pending bool) {
	pk.mu.Lock()
	pk.suffix[value] = suffix
	if pending {
		pk.pending[value] = true
	} else {
		delete(pk.pending, value)
	}
	pk.dirty = true
	pk.mu.Unlock()
}

// PickOne runs a single-choice picker.
func PickOne(p PickParams) (string, error) {
	vals, err := NewPicker(p).Run()
	if err != nil || len(vals) == 0 {
		return "", err
	}
	return vals[0], nil
}

type rowKind int

const (
	rowHeader rowKind = iota
	rowItem
	rowAdd
)

type row struct {
	kind rowKind
	item PickItem
	hint string
}

// moreState is a PickSource's loading progress. Guarded by Picker.mu.
type moreState struct {
	started bool
	loaded  bool
	items   []PickItem
	indexed []indexedItem
	byValue map[string]PickItem
	err     string
}

func (st *moreState) ensureIndex() {
	if len(st.indexed) == len(st.items) && (len(st.items) == 0 || st.byValue != nil) {
		return
	}
	st.indexed = make([]indexedItem, len(st.items))
	st.byValue = make(map[string]PickItem, len(st.items))
	for i, it := range st.items {
		st.indexed[i] = indexPickItem(it)
		if _, exists := st.byValue[it.Value]; !exists {
			st.byValue[it.Value] = it
		}
	}
}

var wordReplacer = strings.NewReplacer("-", " ", "_", " ", ":", " ")

// words splits a query into lowercase words; hyphens, underscores and colons count as
// spaces, so "ai chat" finds category-ai-chat.
func words(s string) []string {
	return strings.Fields(wordReplacer.Replace(strings.ToLower(s)))
}

func matchIndexed(q []string, qCompact string, idx indexedItem) bool {
	ok := true
	for _, w := range q {
		if !strings.Contains(idx.spaced, w) {
			ok = false
			break
		}
	}
	return ok || strings.Contains(idx.compact, qCompact)
}

// matchWords reports whether every query word appears in the item's text, or the query
// typed without spaces appears in the text without them ("aichat" finds ai-chat).
func matchWords(q []string, it PickItem) bool {
	return matchIndexed(q, strings.Join(q, ""), indexPickItem(it))
}

// loadMore starts loading the PickSource, once.
func (pk *Picker) loadMore() {
	pk.mu.Lock()
	defer pk.mu.Unlock()
	if pk.p.More == nil || pk.more.started {
		return
	}
	pk.more.started = true
	go func() {
		items, err := pk.p.More.Load()
		var indexed []indexedItem
		var byValue map[string]PickItem
		if len(items) > 0 {
			indexed = make([]indexedItem, len(items))
			byValue = make(map[string]PickItem, len(items))
			for i, it := range items {
				indexed[i] = indexPickItem(it)
				if _, exists := byValue[it.Value]; !exists {
					byValue[it.Value] = it
				}
			}
		}
		pk.mu.Lock()
		pk.more.loaded, pk.more.items = true, items
		pk.more.indexed, pk.more.byValue = indexed, byValue
		if err != nil {
			pk.more.err = err.Error()
		}
		pk.dirty = true
		pk.rowsDirty = true
		pk.mu.Unlock()
	}()
}

// moreRows are the PickSource's matches for q, best first, skipping items listed in
// the groups already.
func (pk *Picker) moreRows(q []string, qCompact, whole string, listed map[string]bool) []row {
	if pk.p.More == nil || len(q) == 0 {
		return nil
	}
	pk.mu.Lock()
	pk.more.ensureIndex()
	loaded := pk.more.loaded
	loadErr := pk.more.err
	indexed := pk.more.indexed
	pk.mu.Unlock()
	header := row{kind: rowHeader, item: PickItem{Label: pk.p.More.Label}}
	switch {
	case !loaded:
		header.hint = "loading…"
		return []row{header}
	case loadErr != "":
		header.hint = loadErr
		return []row{header}
	}
	type scoredItem struct {
		item  PickItem
		score int
	}
	var found []scoredItem
	for _, idx := range indexed {
		if !listed[idx.item.Value] && matchIndexed(q, qCompact, idx) {
			s := 3
			switch {
			case idx.label == whole || strings.HasSuffix(idx.value, " "+whole):
				s = 0
			case strings.HasPrefix(idx.label, whole):
				s = 1
			case strings.Contains(idx.label, whole):
				s = 2
			}
			found = append(found, scoredItem{item: idx.item, score: s})
		}
	}
	if len(found) == 0 {
		return nil
	}
	slices.SortStableFunc(found, func(a, b scoredItem) int {
		if d := a.score - b.score; d != 0 {
			return d
		}
		return len(a.item.Label) - len(b.item.Label)
	})
	limit := pk.p.More.Limit
	if limit <= 0 {
		limit = 30
	}
	header.hint = fmt.Sprintf("%d match%s", len(found), plural(len(found), "es"))
	if len(found) > limit {
		header.hint = fmt.Sprintf("best %d of %d; type more to narrow", limit, len(found))
		found = found[:limit]
	}
	rows := make([]row, 1, 1+len(found))
	rows[0] = header
	for _, it := range found {
		rows = append(rows, row{kind: rowItem, item: it.item})
	}
	return rows
}

func (pk *Picker) rows() []row {
	return pk.rowsWith(pk.buildRows)
}

func (pk *Picker) rowsWith(build func() []row) []row {
	pk.mu.Lock()
	if !pk.rowsDirty && pk.cachedRows != nil {
		r := pk.cachedRows
		pk.mu.Unlock()
		return r
	}
	// Preserve any invalidation raised while rows are being built.
	pk.rowsDirty = false
	pk.mu.Unlock()

	rows := build()

	pk.mu.Lock()
	pk.cachedRows = rows
	pk.mu.Unlock()

	return rows
}

func (pk *Picker) buildRows() []row {
	filterStr := string(pk.filter)
	q := words(filterStr)
	qCompact := strings.Join(q, "")
	whole := strings.Join(q, " ")

	listed := make(map[string]bool, len(pk.listedSet)+len(pk.custom))
	var rows []row
	exact := false

	appendGroup := func(label, hint string, items []indexedItem) {
		var matched []row
		for _, idx := range items {
			listed[idx.item.Value] = true
			if filterStr != "" && strings.EqualFold(idx.item.Value, filterStr) {
				exact = true
			}
			if len(q) == 0 || matchIndexed(q, qCompact, idx) {
				matched = append(matched, row{kind: rowItem, item: idx.item})
			}
		}
		if len(matched) == 0 {
			return
		}
		if label != "" {
			rows = append(rows, row{kind: rowHeader, item: PickItem{Label: label}, hint: hint})
		}
		rows = append(rows, matched...)
	}

	if len(pk.customIdx) > 0 {
		appendGroup(pk.p.CustomLabel, "", pk.customIdx)
	}
	for gi, g := range pk.p.Groups {
		appendGroup(g.Label, g.Hint, pk.groupIdx[gi])
	}
	more := pk.moreRows(q, qCompact, whole, listed)
	if filterStr != "" {
		for _, r := range more {
			if r.kind == rowItem && strings.EqualFold(r.item.Value, filterStr) {
				exact = true
				break
			}
		}
	}
	rows = append(rows, more...)
	// After the matches, so the cursor lands on a listed item when one matches.
	if pk.p.AddCustom && len(pk.filter) > 0 && !exact {
		v := strings.TrimSpace(filterStr)
		rows = append(rows, row{kind: rowAdd, item: PickItem{Value: v, Label: v}})
	}
	return rows
}

func selectable(r row) bool { return r.kind != rowHeader }

// Run shows the picker and returns the chosen values. Without a terminal it returns
// Initial, or ErrNoTTY when an answer is required.
func (pk *Picker) Run() ([]string, error) {
	if !Interactive() {
		initial := slices.DeleteFunc(slices.Clone(pk.p.Initial), func(v string) bool { return v == "" })
		if len(initial) == 0 && (pk.p.Required || !pk.p.Multi) {
			return nil, ErrNoTTY
		}
		return initial, nil
	}
	fd := int(os.Stdin.Fd())
	old, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	defer term.Restore(fd, old)
	os.Stdout.WriteString("\x1b[?25l")
	defer os.Stdout.WriteString("\x1b[?25h")

	rows := pk.rows()
	pk.cursor = pk.firstSelectable(rows, 0, 1)
	if !pk.p.Multi && len(pk.p.Initial) > 0 {
		for i, r := range rows {
			if r.kind == rowItem && r.item.Value == pk.p.Initial[0] {
				pk.cursor = i
			}
		}
	}
	pk.render(false, "")

	buf := make([]byte, 256)
	tick := time.Now()
	for {
		if err := cmp.Or(pk.p.Context, Context).Err(); err != nil {
			pk.render(true, "")
			return nil, err
		}
		if readable(fd, 80*time.Millisecond) {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				return nil, err
			}
			ks := parseKeys(buf[:n])
			for i := 0; i < len(ks); i++ {
				// Batch contiguous typed filter runes (e.g. paste) into a single filter update.
				if ks[i].name == "" && ks[i].r != 0 && pk.filtering() {
					j := i
					for j < len(ks) && ks[j].name == "" && ks[j].r != 0 {
						pk.filter = append(pk.filter, ks[j].r)
						j++
					}
					pk.errMsg = ""
					pk.setFilter(pk.filter)
					i = j - 1
					continue
				}
				done, vals, err := pk.handle(ks[i])
				if done {
					return vals, err
				}
			}
			pk.render(false, "")
			continue
		}
		pk.mu.Lock()
		changed := pk.dirty
		pk.dirty = false
		anyPending := len(pk.pending) > 0
		pk.mu.Unlock()
		if anyPending && time.Since(tick) >= 80*time.Millisecond {
			pk.frame++
			tick = time.Now()
			changed = true
		}
		if changed {
			pk.render(false, "")
		}
	}
}

type key struct {
	name string // "up", "down", "left", "right", "home", "end", "pgup", "pgdn", "tab", "backtab", "enter", "space", "backspace", "esc", "cancel", "clear", or "" for a typed rune
	r    rune
}

func parseKeys(b []byte) []key {
	var keys []key
	for len(b) > 0 {
		if b[0] == 0x1b {
			if len(b) == 1 {
				return append(keys, key{name: "esc"})
			}
			seq, n := escapeSeq(b)
			if seq != "" {
				keys = append(keys, key{name: seq})
			}
			b = b[n:]
			continue
		}
		switch b[0] {
		case 3:
			keys = append(keys, key{name: "cancel"})
		case '\r', '\n':
			keys = append(keys, key{name: "enter"})
		case '\t':
			keys = append(keys, key{name: "tab"})
		case 0x7f, 0x08:
			keys = append(keys, key{name: "backspace"})
		case 0x15:
			keys = append(keys, key{name: "clear"})
		case ' ':
			keys = append(keys, key{name: "space", r: ' '})
		default:
			r, n := utf8.DecodeRune(b)
			if unicode.IsPrint(r) {
				keys = append(keys, key{r: r})
			}
			b = b[n:]
			continue
		}
		b = b[1:]
	}
	return keys
}

func escapeSeq(b []byte) (string, int) {
	if len(b) < 3 || (b[1] != '[' && b[1] != 'O') {
		return "esc", 1
	}
	switch b[2] {
	case 'A':
		return "up", 3
	case 'B':
		return "down", 3
	case 'C':
		return "right", 3
	case 'D':
		return "left", 3
	case 'H':
		return "home", 3
	case 'F':
		return "end", 3
	case 'Z':
		return "backtab", 3
	}
	if len(b) >= 4 && b[3] == '~' {
		switch b[2] {
		case '1', '7':
			return "home", 4
		case '4', '8':
			return "end", 4
		case '5':
			return "pgup", 4
		case '6':
			return "pgdn", 4
		}
	}
	n := 2 // skip an unknown CSI sequence whole
	for n < len(b) && (b[n] < 0x40 || b[n] > 0x7e) {
		n++
	}
	return "", min(n+1, len(b))
}

func (pk *Picker) handle(k key) (done bool, vals []string, err error) {
	rows := pk.rows()
	pk.errMsg = ""
	cur := func() (row, bool) {
		if pk.cursor >= 0 && pk.cursor < len(rows) {
			return rows[pk.cursor], true
		}
		return row{}, false
	}
	switch k.name {
	case "cancel":
		pk.render(true, "")
		return true, nil, ErrCancel
	case "esc":
		if len(pk.filter) > 0 || pk.typing {
			pk.typing = false
			pk.setFilter(nil)
			return
		}
		pk.render(true, "")
		return true, nil, ErrCancel
	case "up":
		pk.cursor = pk.firstSelectable(rows, pk.cursor-1, -1)
	case "down":
		pk.cursor = pk.firstSelectable(rows, pk.cursor+1, 1)
	case "pgup":
		pk.cursor = pk.firstSelectable(rows, max(pk.cursor-pk.window(termHeight()), 0), 1)
	case "pgdn":
		pk.cursor = pk.firstSelectable(rows, min(pk.cursor+pk.window(termHeight()), len(rows)-1), -1)
	case "home":
		pk.cursor = pk.firstSelectable(rows, 0, 1)
	case "end":
		pk.cursor = pk.firstSelectable(rows, len(rows)-1, -1)
	case "left", "backtab":
		pk.cursor = pk.jumpGroup(rows, -1)
	case "right", "tab":
		pk.cursor = pk.jumpGroup(rows, 1)
	case "backspace":
		if len(pk.filter) > 0 {
			pk.setFilter(pk.filter[:len(pk.filter)-1])
		} else {
			pk.typing = false
		}
	case "clear":
		pk.setFilter(nil)
	case "space":
		// In a multi-select, space always selects, as in every list; a search is typed
		// without spaces ("aichat" still finds ai-chat, see matchWords).
		if !pk.p.Multi {
			if pk.filtering() {
				pk.setFilter(append(pk.filter, ' '))
			}
			return
		}
		if r, ok := cur(); ok {
			if r.kind == rowAdd {
				pk.addCustom(r.item.Value)
			} else {
				pk.toggle(r.item.Value)
			}
		}
	case "enter":
		r, ok := cur()
		if pk.p.Multi {
			if ok && r.kind == rowAdd {
				pk.addCustom(r.item.Value)
				return
			}
			if pk.p.Required && len(pk.order) == 0 {
				pk.errMsg = "select at least one (space)"
				return
			}
			pk.render(true, pk.summary())
			return true, slices.Clone(pk.order), nil
		}
		if !ok {
			return
		}
		if r.kind == rowAdd && pk.p.Validate != nil {
			if verr := pk.p.Validate(r.item.Value); verr != nil {
				pk.errMsg = fmt.Sprintf("%q: %v", r.item.Value, verr)
				return
			}
		}
		pk.render(true, Visual(r.item.Label))
		return true, []string{r.item.Value}, nil
	default:
		switch {
		case k.r == 0:
		case pk.filtering():
			pk.setFilter(append(pk.filter, k.r))
		case k.r == '/':
			pk.typing = true
		default:
			for _, sk := range pk.p.Keys {
				if sk.Key == k.r {
					v := ""
					if r, ok := cur(); ok && r.kind == rowItem {
						v = r.item.Value
					}
					sk.Run(v)
				}
			}
		}
	}
	return
}

// filtering reports whether typed letters go to the filter: always without Keys,
// and after "/" with them.
func (pk *Picker) filtering() bool { return len(pk.p.Keys) == 0 || pk.typing }

func (pk *Picker) setFilter(f []rune) {
	pk.filter = f
	if len(f) > 0 {
		pk.loadMore()
	}
	pk.offset = 0
	pk.mu.Lock()
	pk.rowsDirty = true
	pk.mu.Unlock()
	pk.cursor = pk.firstSelectable(pk.rows(), 0, 1)
}

func (pk *Picker) toggle(v string) {
	if pk.selected[v] {
		delete(pk.selected, v)
		pk.order = slices.DeleteFunc(pk.order, func(s string) bool { return s == v })
		return
	}
	pk.selected[v] = true
	pk.order = append(pk.order, v)
	// A pick found by search joins the custom items, so it stays listed (and
	// deselectable) once the search is cleared.
	if it, ok := pk.moreItem(v); ok && !pk.listed(v) {
		pk.custom = append(pk.custom, it)
		pk.customIdx = append(pk.customIdx, indexPickItem(it))
		pk.mu.Lock()
		pk.rowsDirty = true
		pk.mu.Unlock()
	}
}

// listed reports whether v is among the groups' or custom items already.
func (pk *Picker) listed(v string) bool {
	if pk.listedSet[v] {
		return true
	}
	return slices.ContainsFunc(pk.custom, func(it PickItem) bool { return it.Value == v })
}

func (pk *Picker) moreItem(v string) (PickItem, bool) {
	pk.mu.Lock()
	defer pk.mu.Unlock()
	pk.more.ensureIndex()
	it, ok := pk.more.byValue[v]
	return it, ok
}

func (pk *Picker) addCustom(v string) {
	if pk.p.Validate != nil {
		if err := pk.p.Validate(v); err != nil {
			pk.errMsg = fmt.Sprintf("%q: %v", v, err)
			return
		}
	}
	if !slices.ContainsFunc(pk.custom, func(it PickItem) bool { return it.Value == v }) {
		it := PickItem{Value: v, Label: v}
		pk.custom = append(pk.custom, it)
		pk.customIdx = append(pk.customIdx, indexPickItem(it))
		pk.mu.Lock()
		pk.rowsDirty = true
		pk.mu.Unlock()
	}
	if !pk.selected[v] {
		pk.toggle(v)
	}
	pk.setFilter(nil)
}

func (pk *Picker) firstSelectable(rows []row, from, dir int) int {
	n := len(rows)
	if n == 0 {
		return 0
	}
	for i := range n {
		j := ((from+i*dir)%n + n) % n // wraps both ways
		if selectable(rows[j]) {
			return j
		}
	}
	return 0
}

func (pk *Picker) jumpGroup(rows []row, dir int) int {
	i := pk.cursor + dir
	for i >= 0 && i < len(rows) && rows[i].kind != rowHeader {
		i += dir
	}
	if dir < 0 { // to the previous group's header
		i--
		for i >= 0 && rows[i].kind != rowHeader {
			i--
		}
	}
	if i < 0 || i >= len(rows) {
		return pk.cursor
	}
	return pk.firstSelectable(rows, i+1, 1)
}

func (pk *Picker) window(height int) int {
	return min(max(height-7, 5), 20)
}

func (pk *Picker) labelFor(v string) string {
	if it, ok := pk.moreItem(v); ok {
		return it.Label
	}
	for _, it := range pk.custom {
		if it.Value == v {
			return it.Label
		}
	}
	for _, g := range pk.p.Groups {
		for _, it := range g.Items {
			if it.Value == v {
				return it.Label
			}
		}
	}
	return v
}

func (pk *Picker) summary() string {
	if len(pk.order) == 0 {
		return "nothing selected"
	}
	var labels []string
	for _, v := range pk.order[:min(3, len(pk.order))] {
		labels = append(labels, Visual(pk.labelFor(v)))
	}
	s := strings.Join(labels, ", ")
	if len(pk.order) > 3 {
		s += fmt.Sprintf(" +%d more", len(pk.order)-3)
	}
	return s
}

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// render redraws the picker in place. final collapses it to clack's answered form:
// summary set on submit, empty on cancel.
func (pk *Picker) render(final bool, summary string) {
	width, height := TermSize()
	var lines []string
	add := func(s string) { lines = append(lines, Truncate(s, width-1)) }

	if final {
		add(Gray(symbols.BAR))
		if summary == "" {
			add(Red(symbols.STEP_CANCEL) + "  " + pk.p.Message)
			add(Gray(symbols.BAR) + "  " + Dim("cancelled"))
		} else {
			add(Green(symbols.STEP_SUBMIT) + "  " + pk.p.Message)
			add(Gray(symbols.BAR) + "  " + Dim(summary))
		}
		pk.draw(lines, true)
		return
	}

	rows := pk.rows()
	bar := Cyan(symbols.BAR) + "  "
	head := Cyan(symbols.STEP_ACTIVE) + "  " + Bold(pk.p.Message)
	if pk.p.Multi {
		head += Dim(fmt.Sprintf(" · %d selected", len(pk.order)))
	}
	add(Gray(symbols.BAR))
	add(head)
	hasHeader := false
	matches := 0
	for _, r := range rows {
		if r.kind == rowHeader {
			hasHeader = true
		} else if r.kind == rowItem {
			matches++
		}
	}
	if len(pk.filter) > 0 || pk.typing {
		add(bar + Dim("filter: ") + Visual(string(pk.filter)) + "▏ " + Dim(fmt.Sprintf("%d match%s", matches, plural(matches, "es"))))
	}

	win := pk.window(height)
	if pk.cursor < pk.offset {
		pk.offset = pk.cursor
	}
	if pk.cursor >= pk.offset+win {
		pk.offset = pk.cursor - win + 1
	}
	// Show a group's header above its first visible item.
	if pk.offset > 0 && pk.offset < len(rows) && rows[pk.offset-1].kind == rowHeader && pk.cursor == pk.offset {
		pk.offset--
	}
	end := min(pk.offset+win, len(rows))

	var visible []string
	type visState struct {
		suffix    string
		hasSuffix bool
		pending   bool
	}
	var vis []visState
	if end > pk.offset {
		vis = make([]visState, end-pk.offset)
		pk.mu.Lock()
		for i := pk.offset; i < end; i++ {
			r := rows[i]
			if r.kind == rowItem {
				s, ok := pk.suffix[r.item.Value]
				vis[i-pk.offset] = visState{suffix: s, hasSuffix: ok, pending: pk.pending[r.item.Value]}
			}
		}
		pk.mu.Unlock()
	}
	if pk.offset > 0 {
		add(bar + Dim(fmt.Sprintf("↑ %d more", pk.offset)))
	}
	for i := pk.offset; i < end; i++ {
		r := rows[i]
		switch r.kind {
		case rowHeader:
			h := Cyan("▸ " + Visual(r.item.Label))
			if r.hint != "" {
				h += "  " + Dim(r.hint)
			}
			add(bar + h)
		case rowAdd:
			label := "+ add “" + Visual(r.item.Label) + "”"
			if i == pk.cursor {
				add(bar + Green("→ ") + Bold(label))
			} else {
				add(bar + "  " + label)
			}
		case rowItem:
			st := vis[i-pk.offset]
			visible = append(visible, r.item.Value)
			add(bar + pk.itemLine(r.item, i == pk.cursor, st.suffix, st.hasSuffix, st.pending))
		}
	}
	if end < len(rows) {
		add(bar + Dim(fmt.Sprintf("↓ %d more", len(rows)-end)))
	}
	if len(rows) == 0 {
		add(bar + Dim("no matches"))
	}
	if pk.errMsg != "" {
		add(bar + Red(pk.errMsg))
	}
	add(bar + Gray(pk.help(hasHeader)))
	add(Cyan(symbols.BAR_END))
	pk.draw(lines, false)

	if pk.p.OnVisible != nil {
		if key := strings.Join(visible, "\x00"); key != pk.lastVisible {
			pk.lastVisible = key
			pk.p.OnVisible(visible)
		}
	}
}

// itemLine expects pk.mu held, for the live suffix.
// boldAll makes s bold, colors kept. Dim text is undimmed first: bold and dim share a
// reset code, so dim inside bold would end the bold early.
func boldAll(s string) string {
	s = strings.ReplaceAll(s, "\x1b[2m", "")
	s = strings.ReplaceAll(s, "\x1b[22m", "")
	return Bold(s)
}

func (pk *Picker) itemLine(it PickItem, atCursor bool, liveSuffix string, hasLiveSuffix, pending bool) string {
	label := Visual(it.Label)
	var mark string
	switch {
	case pk.p.Multi && pk.selected[it.Value]:
		mark = Green(symbols.CHECKBOX_SELECTED)
	case pk.p.Multi:
		mark = Gray(symbols.CHECKBOX_INACTIVE)
	case atCursor:
		mark = Green(symbols.RADIO_ACTIVE)
	default:
		mark = Gray(symbols.RADIO_INACTIVE)
	}
	rest := label
	if it.Hint != "" {
		rest += "  " + it.Hint
	}
	suffix := it.Suffix
	if hasLiveSuffix {
		suffix = liveSuffix
	}
	if pending {
		suffix = Gray(spinFrames[pk.frame%len(spinFrames)])
	}
	if suffix != "" {
		rest += "  " + suffix
	}
	if atCursor { // the whole row stands out: name, hint and latency
		return Green("→ ") + mark + " " + boldAll(rest)
	}
	return "  " + mark + " " + rest
}

func (pk *Picker) help(hasHeader bool) string {
	// What a narrow terminal cuts off is at the end.
	parts := []string{"↑/↓ navigate", "enter confirm"}
	if hasHeader {
		parts = append(parts, "←/→ group")
	}
	if pk.p.Multi {
		parts = append(parts, "space select")
	}
	switch {
	case len(pk.p.Keys) > 0:
		for _, k := range pk.p.Keys {
			parts = append(parts, k.Help)
		}
		parts = append(parts, "/ filter")
	case pk.p.AddCustom:
		parts = append(parts, "type to filter or add")
	default:
		parts = append(parts, "type to filter")
	}
	return strings.Join(parts, " • ")
}

func (pk *Picker) draw(lines []string, final bool) {
	var b strings.Builder
	b.WriteString("\x1b[?2026h")
	previous := pk.drawn.rows(TermWidth())
	b.WriteString(toFirstRow(previous))
	for i, line := range lines {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(line)
		b.WriteString("\x1b[K")
	}
	if previous > len(lines) {
		b.WriteString("\x1b[J")
	}
	if final {
		b.WriteString("\r\n")
	}
	b.WriteString("\x1b[?2026l")
	os.Stdout.WriteString(b.String())
	pk.drawn = drawnLines(lines)
}

func plural(n int, suffix string) string {
	if n == 1 {
		return ""
	}
	return suffix
}
