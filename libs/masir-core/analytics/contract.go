package analytics

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

const SchemaVersion = 1

// EventID is random, valid as a PostHog UUID, and unrelated to the machine or user.
func EventID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:36], b[10:16])
	return string(out[:])
}

// Operation supplies a common denominator and correlation ID for one attempt.
// Repeated retries within the operation keep its ID; a new attempt gets a new ID.
type Operation struct {
	ID      string
	Name    string
	Source  string
	Started time.Time
}

func NewOperation(name, source string) Operation {
	return Operation{ID: EventID(), Name: name, Source: source, Started: time.Now()}
}
func (o Operation) Props(outcome string) map[string]any {
	p := map[string]any{"operation_id": o.ID, "operation": o.Name, "source": o.Source}
	if outcome != "" {
		p["outcome"] = outcome
		p["success"] = outcome == "success"
		p["duration_ms"] = time.Since(o.Started).Milliseconds()
	}
	return p
}

// ValidEventID checks the canonical UUID spelling accepted by the wire contract.
func ValidEventID(id string) bool { return isValidEventUUID(id) }
