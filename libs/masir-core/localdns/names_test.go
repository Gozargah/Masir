package localdns

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestALostQuestionIsAskedAgain(t *testing.T) {
	lost := func(ctx context.Context) bool { <-ctx.Done(); return false }
	late := func(ctx context.Context, _ int32) bool {
		select {
		case <-time.After(5 * time.Second):
			return true
		case <-ctx.Done():
			return false
		}
	}
	for name, tc := range map[string]struct {
		ask  func(ctx context.Context, n int32) bool
		want bool
		took time.Duration
	}{
		"answered at once":          {func(context.Context, int32) bool { return true }, true, 0},
		"the first is lost":         {func(ctx context.Context, n int32) bool { return n > 1 || lost(ctx) }, true, askAgain},
		"refused until DNS is up":   {func(_ context.Context, n int32) bool { return n > 2 }, true, 2 * askAgain},
		"a slow line's late answer": {late, true, 5 * time.Second},
		"nothing answers":           {func(ctx context.Context, _ int32) bool { return lost(ctx) }, false, lookupTime},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), lookupTime)
				defer cancel()
				var n atomic.Int32
				begin := time.Now()
				got := anyAnswer(ctx, askAgain, func(ctx context.Context) bool { return tc.ask(ctx, n.Add(1)) })
				if took := time.Since(begin); got != tc.want || took != tc.took {
					t.Errorf("got %v after %v, want %v after %v", got, took, tc.want, tc.took)
				}
			})
		})
	}
}
