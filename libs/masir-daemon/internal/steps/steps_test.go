package steps

import (
	"context"
	"testing"
	"time"
)

func TestStepsAddUpAndLeaveOutTheInstantOnes(t *testing.T) {
	ctx, s := With(context.Background())
	past := func(d time.Duration) { s.last = time.Now().Add(-d) }
	past(20 * time.Millisecond)
	Mark(ctx, "tunnel")
	Mark(ctx, "nothing")
	past(3 * time.Second)
	Mark(context.WithoutCancel(ctx), "DNS")
	past(time.Second)
	Mark(ctx, "tunnel")
	if len(s.steps) != 3 || s.steps[0].took < 1020*time.Millisecond || s.steps[2].took < 3*time.Second {
		t.Fatalf("steps = %+v", s.steps)
	}
	s.steps[0].took, s.steps[1].took, s.steps[2].took = 1020*time.Millisecond, 0, 3*time.Second
	if got, want := s.String(), "tunnel 1020, DNS 3000"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
	Mark(context.Background(), "untimed") // must not panic
}
