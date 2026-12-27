// Package steps times the parts of one request, so its log line can say which part a slow
// one waited for.
package steps

import (
	"context"
	"fmt"
	"strings"
	"time"
)

type key struct{}

type step struct {
	name string
	took time.Duration
}

// Steps belongs to the goroutine that serves the request.
type Steps struct {
	last  time.Time
	steps []step
}

// With starts timing. Mark finds the Steps through the returned context.
func With(ctx context.Context) (context.Context, *Steps) {
	s := &Steps{last: time.Now()}
	return context.WithValue(ctx, key{}, s), s
}

// Mark ends the step called name: it took the time since the previous mark. A name used
// again adds up. A context that isn't timed is left alone.
func Mark(ctx context.Context, name string) {
	s, ok := ctx.Value(key{}).(*Steps)
	if !ok {
		return
	}
	now := time.Now()
	took := now.Sub(s.last)
	s.last = now
	for i := range s.steps {
		if s.steps[i].name == name {
			s.steps[i].took += took
			return
		}
	}
	s.steps = append(s.steps, step{name, took})
}

// String lists the steps that took a millisecond or more, in order: "tunnel 60, DNS 12".
func (s *Steps) String() string {
	var parts []string
	for _, st := range s.steps {
		if ms := st.took.Milliseconds(); ms > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", st.name, ms))
		}
	}
	return strings.Join(parts, ", ")
}
