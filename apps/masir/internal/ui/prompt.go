package ui

import (
	"context"
	"errors"
	"os"

	"github.com/orochaa/go-clack/core"
	"github.com/orochaa/go-clack/prompts"
	"golang.org/x/term"
)

// ErrCancel is returned when the user cancels a prompt (Esc or Ctrl-C).
var ErrCancel = core.ErrCancelPrompt

// ErrNoTTY is returned by prompts that need an answer but have no terminal to ask on.
var ErrNoTTY = errors.New("this needs an interactive terminal; pass the value as an argument or flag")

// Context ends every prompt when it is done. main sets it to the one signals cancel: a
// waiting prompt reads the keyboard, and would otherwise not notice.
var Context = context.Background()

func IsCancel(err error) bool { return errors.Is(err, ErrCancel) }

// Interactive reports whether there's a terminal to prompt on.
func Interactive() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// Unsized reports whether the terminal says it has no width. That is a program's (`ssh -tt`
// run by a script): nobody looks at it, and Text and TextUntil can't draw in it.
func Unsized() bool {
	width, _, err := term.GetSize(int(os.Stdout.Fd()))
	return err == nil && width == 0
}

type Option[T comparable] struct {
	Label string
	Hint  string
	Value T
}

// Text asks for a string. def is shown as a placeholder and returned on empty input;
// without a terminal def is returned, or ErrNoTTY when there's none.
func Text(msg, def string, validate func(string) error) (string, error) {
	if !Interactive() {
		if def == "" {
			return "", ErrNoTTY
		}
		return def, nil
	}
	answer := func(v string) string {
		if v == "" {
			return def
		}
		return v
	}
	params := prompts.TextParams{Context: Context, Message: msg, Placeholder: def}
	if validate != nil {
		// Checked inside the prompt, so a mistake can be corrected instead of typed again.
		params.Validate = func(v string) error { return validate(answer(v)) }
	}
	v, err := prompts.Text(params)
	if err != nil {
		return "", err
	}
	return answer(v), nil
}

// TextUntil asks for a string that validate accepts, until ctx is done.
func TextUntil(ctx context.Context, msg string, validate func(string) error) (string, error) {
	if !Interactive() {
		return "", ErrNoTTY
	}
	return prompts.Text(prompts.TextParams{Context: ctx, Message: msg, Validate: validate})
}

func Confirm(msg string, def bool) (bool, error) {
	if !Interactive() {
		return def, nil
	}
	return prompts.Confirm(prompts.ConfirmParams{Context: Context, Message: msg, InitialValue: def})
}

// fitOption cuts an option to one row of a terminal w columns wide: a list counts its rows,
// and one that wraps pushes its question off the screen. The hint goes first.
func fitOption(label, hint string, w int) (string, string) {
	const around = 8 // "│ ● " before the label, the hint's parentheses, and a margin
	room := w - around
	label = Truncate(label, max(room, 1))
	if room -= Width(label) + 1; room < 8 {
		return label, ""
	}
	return label, Truncate(hint, room)
}

// Select picks one option; long lists get type-to-filter. Without a terminal it
// returns initial, or the first option.
func Select[T comparable](msg string, opts []Option[T], initial T) (T, error) {
	if !Interactive() {
		var zero T
		if initial != zero || len(opts) == 0 {
			return initial, nil
		}
		return opts[0].Value, nil
	}
	// go-clack gets positions, not values: it swaps an empty string value for the
	// option's label, and would confuse options that share a label.
	options := make([]*prompts.SelectOption[int], len(opts))
	start := 0
	for i, o := range opts {
		label, hint := fitOption(o.Label, o.Hint, TermWidth())
		options[i] = &prompts.SelectOption[int]{Label: label, Hint: hint, Value: i}
		if o.Value == initial {
			start = i
		}
	}
	i, err := prompts.Select(prompts.SelectParams[int]{Context: Context, Message: msg, Options: options, InitialValue: start, Filter: len(opts) > 12})
	if err != nil {
		var zero T
		return zero, err
	}
	return opts[i].Value, nil
}

// MultiSelect picks any number of options; required refuses an empty answer.
func MultiSelect[T comparable](msg string, opts []Option[T], initial []T, required bool) ([]T, error) {
	if !Interactive() {
		if required && len(initial) == 0 {
			return nil, ErrNoTTY
		}
		return initial, nil
	}
	selected := map[T]bool{}
	for _, v := range initial {
		selected[v] = true
	}
	options := make([]*prompts.MultiSelectOption[int], len(opts))
	for i, o := range opts {
		label, hint := fitOption(o.Label, o.Hint, TermWidth())
		options[i] = &prompts.MultiSelectOption[int]{Label: label, Hint: hint, Value: i, IsSelected: selected[o.Value]}
	}
	picked, err := prompts.MultiSelect(prompts.MultiSelectParams[int]{Context: Context, Message: msg, Options: options, Required: required, Filter: len(opts) > 12})
	if err != nil {
		return nil, err
	}
	out := make([]T, len(picked))
	for j, i := range picked {
		out[j] = opts[i].Value
	}
	return out, nil
}
