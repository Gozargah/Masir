package order

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestMove(t *testing.T) {
	all := []string{"a", "b", "c", "d"}
	for _, tc := range []struct {
		ids, before, want string
		err               error
	}{
		{ids: "a", before: "c", want: "b a c d"},
		{ids: "d", before: "a", want: "d a b c"},
		{ids: "a", want: "b c d a"},
		{ids: "d", want: "a b c d"},
		{ids: "b", before: "c", want: "a b c d"},
		{ids: "d a", before: "c", want: "b d a c"},
		{ids: "c a", want: "b d c a"},
		{ids: "d c b a", want: "d c b a"},
		{ids: "", err: ErrInvalid},
		{ids: "a a", before: "c", err: ErrInvalid},
		{ids: "a b", before: "b", err: ErrInvalid},
		{ids: "gone", before: "a", err: ErrNotFound},
		{ids: "a gone", before: "c", err: ErrNotFound},
		{ids: "a", before: "gone", err: ErrNotFound},
	} {
		got, err := Move(all, strings.Fields(tc.ids), tc.before)
		if !errors.Is(err, tc.err) || !slices.Equal(got, strings.Fields(tc.want)) {
			t.Errorf("move %q before %q = %v, %v; want %q, %v", tc.ids, tc.before, got, err, tc.want, tc.err)
		}
		if strings.Join(all, " ") != "a b c d" {
			t.Fatalf("the list itself changed: %v", all)
		}
	}
}
