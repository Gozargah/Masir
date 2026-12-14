// Package invitation coordinates the optional GitHub invitation between the
// desktop app and interactive CLI. It stores no command names or network data.
package invitation

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

const (
	Repository   = "https://github.com/Gozargah/Masir"
	MaxOffers    = 2
	RetryWait    = 7 * 24 * time.Hour
	requiredWins = 3
)

// History also decodes the desktop's original, local-only preferences.
type History struct {
	Starred bool      `json:"starred,omitempty"`
	Offers  int       `json:"star_prompt_offers,omitempty"`
	NextAt  time.Time `json:"star_prompt_next_at,omitzero"`
}

type state struct {
	History
	Wins     int  `json:"cli_wins,omitempty"`
	Verified bool `json:"cli_verified,omitempty"`
}

func (h History) Eligible(now time.Time) bool {
	return !h.Starred && h.Offers < MaxOffers && !now.Before(h.NextAt)
}

func (h *History) claim(now time.Time) bool {
	if !h.Eligible(now) {
		return false
	}
	h.Offers++
	if h.Offers < MaxOffers {
		h.NextAt = now.UTC().Add(RetryWait)
	} else {
		h.NextAt = time.Time{}
	}
	return true
}

// CLIWin counts one completed interactive action. A successful connectivity
// check in either connect or status can establish the connection requirement.
func CLIWin(dir string, now time.Time, verified bool) bool {
	show, _ := update(dir, func(s *state) bool {
		if s.Starred || s.Offers >= MaxOffers {
			return false
		}
		s.Wins = min(s.Wins+1, requiredWins)
		s.Verified = s.Verified || verified
		return s.Wins == requiredWins && s.Verified && s.claim(now)
	})
	return show
}

// CLIRecordWin counts a completed interactive action without claiming an offer.
func CLIRecordWin(dir string, verified bool) {
	_, _ = update(dir, func(s *state) bool {
		if s.Starred || s.Offers >= MaxOffers {
			return false
		}
		s.Wins = min(s.Wins+1, requiredWins)
		s.Verified = s.Verified || verified
		return false
	})
}

// ClaimDesktop runs before sizing the panel. An isolated preview has no
// shared directory. A stale desktop snapshot must never reset a CLI offer.
func (h *History) ClaimDesktop(dir string, now time.Time) bool {
	if dir == "" {
		return h.claim(now)
	}
	var latest History
	show, _ := update(dir, func(s *state) bool {
		s.merge(*h)
		if !s.claim(now) {
			// Cache a CLI cooldown or retirement instead of reading on every open.
			*h = s.History
			return false
		}
		latest = s.History
		return true
	})
	if show {
		*h = latest
	}
	return show
}

// Sync merges an existing desktop history on upgrade or after opening GitHub.
// It reports whether the shared state reflects h (true on no-op or persisted write,
// false when the lock or storage could not be updated).
func (h History) Sync(dir string) bool {
	if dir == "" || (!h.Starred && h.Offers <= 0) {
		return true
	}
	_, ok := update(dir, func(s *state) bool { s.merge(h); return false })
	return ok
}

func (s *state) merge(h History) {
	if h.Offers > s.Offers {
		s.Offers, s.NextAt = h.Offers, h.NextAt
	}
	if h.Starred {
		s.Starred, s.NextAt = true, time.Time{}
	}
}

// Contention or unavailable storage skips the invitation. Hold a separate
// lock across the atomic replacement so simultaneous commands cannot both win.
func update(dir string, change func(*state) bool) (show bool, ok bool) {
	if dir == "" {
		return false, false
	}
	path := filepath.Join(dir, "github-invitation.json")
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return false, false
	}
	defer lock.Close()
	if !tryLock(lock) {
		return false, false
	}

	var s state
	data, err := os.ReadFile(path)
	if err == nil {
		if json.Unmarshal(data, &s) != nil {
			return false, false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, false
	}
	old := s
	show = change(&s)
	if s == old {
		return false, true
	}
	tmp, err := os.CreateTemp(dir, ".invitation-*")
	if err != nil {
		return false, false
	}
	defer os.Remove(tmp.Name())
	err = json.NewEncoder(tmp).Encode(s)
	if tmp.Close() != nil || err != nil || os.Rename(tmp.Name(), path) != nil {
		return false, false
	}
	return show, true
}
