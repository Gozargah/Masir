package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"

	coreanalytics "github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
	"github.com/posthog/posthog-go"
)

const outboxDir = "analytics/outbox"
const maxOutboxBytes = 256 << 10
const maxOutboxEvents = 100

type queuedEvent struct {
	Capture   *posthog.Capture   `json:"capture,omitempty"`
	Exception *posthog.Exception `json:"exception,omitempty"`
}

func messageID(m posthog.Message) string {
	switch e := m.(type) {
	case posthog.Capture:
		return e.Uuid
	case posthog.Exception:
		return e.Uuid
	}
	return ""
}
func apiMessageID(m posthog.APIMessage) string {
	switch e := m.(type) {
	case posthog.CaptureInApi:
		return e.Uuid
	case posthog.ExceptionInApi:
		return e.Uuid
	}
	return ""
}

func (c *Client) trackDelivery(id string, ack bool) bool {
	if id == "" {
		return false
	}
	c.deliveryMu.Lock()
	defer c.deliveryMu.Unlock()
	if c.deliveries == nil {
		c.deliveries = map[string]bool{}
	}
	if _, exists := c.deliveries[id]; !exists && len(c.deliveries) >= maxOutboxEvents {
		for k, wasAcked := range c.deliveries {
			if wasAcked {
				delete(c.deliveries, k)
			}
		}
	}
	if _, exists := c.deliveries[id]; !exists && len(c.deliveries) >= maxOutboxEvents {
		return false
	}
	c.deliveries[id] = ack
	return true
}

func (c *Client) deleteDelivery(id string) {
	if id == "" {
		return
	}
	c.deliveryMu.Lock()
	delete(c.deliveries, id)
	c.deliveryMu.Unlock()
}

// Success removes the durable outbox record as soon as the delivery is confirmed
// (or queues an acknowledgement if removal is temporarily impossible).
func (c *Client) Success(m posthog.APIMessage) {
	id := apiMessageID(m)
	if id == "" {
		return
	}
	if c.dir != "" && validEventID(id) {
		path := filepath.Join(c.dir, outboxDir, id+".json")
		if err := userfs.Remove(path); err == nil || errors.Is(err, fs.ErrNotExist) {
			c.deleteDelivery(id)
			c.outboxDirty.Store(true)
			return
		}
	}
	c.trackDelivery(id, true)
}
func (c *Client) Failure(m posthog.APIMessage, _ error) {
	c.deliveryMu.Lock()
	delete(c.deliveries, apiMessageID(m))
	c.deliveryFailures++
	c.deliveryMu.Unlock()
}

// enqueue saves before handing a message to the SDK. The outbox is bounded and
// best effort; analytics failures never fail the person's operation.
func (c *Client) enqueue(m posthog.Message) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled || c.api == nil {
		return false
	}
	persisted := false
	id := messageID(m)
	if c.dir != "" && id != "" {
		q := queuedEvent{}
		switch e := m.(type) {
		case posthog.Capture:
			q.Capture = &e
		case posthog.Exception:
			q.Exception = &e
		}
		raw, err := json.Marshal(q)
		if err == nil && len(raw) <= maxSpoolEventBytes {
			dir := filepath.Join(c.dir, outboxDir)
			if !c.outboxReady {
				if userfs.MkdirAll(dir) == nil {
					c.outboxReady = true
				}
			}
			if c.outboxReady {
				c.pruneOutbox(dir, len(raw))
				name := id + ".json"
				if userfs.Write(filepath.Join(dir, name), raw) == nil {
					if c.trackDelivery(id, false) {
						persisted = true
						if c.outboxIndexed {
							c.outboxItems = append(c.outboxItems, outboxItem{
								name: name,
								id:   id,
								size: int64(len(raw)),
								at:   time.Now(),
							})
							c.outboxTotalBytes += int64(len(raw))
						}
					} else {
						_ = userfs.Remove(filepath.Join(dir, name))
					}
				}
			}
		}
	}
	c.deliveryMu.Lock()
	if c.dir != "" && !persisted {
		c.queueDrops++
	}
	c.deliveryMu.Unlock()
	if !c.deliverable() {
		// Not in flight, so DrainOutbox sends it once a server is connected.
		c.deleteDelivery(id)
		return persisted
	}
	if err := c.api.Enqueue(m); err != nil {
		c.Failure(m.APIfy(), err)
	}
	return persisted
}

// replayProperties re-applies the flat property allowlist to a stored event, so one
// written by an older version loses what is no longer sent.
func replayProperties(in posthog.Properties) posthog.Properties {
	out := posthog.Properties(coreanalytics.Properties(map[string]any(in)))
	out["$process_person_profile"] = false
	return out
}

// DrainOutbox replays at the existing analytics cadence. SDK retries keep the
// same UUID, so an ambiguous acknowledgement cannot create a new logical event.
func (c *Client) DrainOutbox(ctx context.Context) {
	if !c.Enabled() || !c.deliverable() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.enabled || c.api == nil || c.dir == "" {
		return
	}
	dir := filepath.Join(c.dir, outboxDir)
	entries, _ := userfs.ReadDir(dir)
	for _, e := range entries {
		if ctx.Err() != nil {
			return
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		path := filepath.Join(dir, e.Name())
		c.deliveryMu.Lock()
		ack, active := c.deliveries[id]
		c.deliveryMu.Unlock()
		if ack {
			_ = userfs.Remove(path)
			c.deleteDelivery(id)
			continue
		}
		if active {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxSpoolEventBytes || time.Since(info.ModTime()) > maxSpoolAge {
			_ = userfs.Remove(path)
			c.deleteDelivery(id)
			continue
		}
		raw, err := userfs.ReadFile(path)
		if err != nil {
			continue
		}
		var q queuedEvent
		if json.Unmarshal(raw, &q) != nil {
			_ = userfs.Remove(path)
			c.deleteDelivery(id)
			continue
		}
		var m posthog.Message
		if q.Capture != nil {
			e := *q.Capture
			if !knownEvent(e.Event) || e.Timestamp.IsZero() || time.Since(e.Timestamp) > maxSpoolAge || time.Until(e.Timestamp) > time.Minute {
				_ = userfs.Remove(path)
				c.deleteDelivery(id)
				continue
			}
			e.Properties = replayProperties(e.Properties)
			e = posthog.Capture{Uuid: e.Uuid, DistinctId: e.DistinctId, Timestamp: e.Timestamp, Event: e.Event, Properties: e.Properties}
			m = e
		} else if q.Exception != nil {
			e := *q.Exception
			if len(e.ExceptionList) != 1 || !knownEvent(e.ExceptionList[0].Type) || e.Timestamp.IsZero() || time.Since(e.Timestamp) > maxSpoolAge || time.Until(e.Timestamp) > time.Minute {
				_ = userfs.Remove(path)
				c.deleteDelivery(id)
				continue
			}
			e.Properties = replayProperties(e.Properties)
			e.DebugImages = nil
			e.ExceptionList[0].Value = coreanalytics.SanitizeMessage(e.ExceptionList[0].Value)
			e.ExceptionList[0].Stacktrace = cleanStack(e.ExceptionList[0].Stacktrace)
			fingerprint := exceptionFingerprint(e.ExceptionList[0].Type, e.Properties, e.ExceptionList[0].Stacktrace)
			e = posthog.Exception{Uuid: e.Uuid, DistinctId: e.DistinctId, Timestamp: e.Timestamp, Properties: e.Properties, ExceptionList: e.ExceptionList, ExceptionFingerprint: &fingerprint}
			m = e
		}
		if m == nil || messageID(m) != id || !validEventID(id) {
			_ = userfs.Remove(path)
			c.deleteDelivery(id)
			continue
		}
		// Only replay this install's events. Opt-out must never resurrect an old ID.
		sameID := q.Capture != nil && q.Capture.DistinctId == c.installID || q.Exception != nil && q.Exception.DistinctId == c.installID
		if !sameID {
			_ = userfs.Remove(path)
			c.deleteDelivery(id)
			continue
		}
		if !c.trackDelivery(id, false) {
			_ = userfs.Remove(path)
			continue
		}
		if err := c.api.Enqueue(m); err != nil {
			c.Failure(m.APIfy(), err)
		}
	}
	c.outboxIndexed = false // DrainOutbox may have deleted acknowledged/corrupt files
	c.outboxItems = nil
	c.outboxTotalBytes = 0
}
func (c *Client) loadOutboxIndex(dir string) {
	entries, _ := userfs.ReadDir(dir)
	c.outboxItems = make([]outboxItem, 0, len(entries))
	c.outboxTotalBytes = 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		i, err := e.Info()
		if err != nil {
			continue
		}
		c.outboxItems = append(c.outboxItems, outboxItem{
			name: e.Name(),
			id:   strings.TrimSuffix(e.Name(), ".json"),
			size: i.Size(),
			at:   i.ModTime(),
		})
		c.outboxTotalBytes += i.Size()
	}
	sort.Slice(c.outboxItems, func(i, j int) bool { return c.outboxItems[i].at.Before(c.outboxItems[j].at) })
	c.outboxIndexed = true
}

func (c *Client) pruneOutbox(dir string, adding int) {
	if !c.outboxIndexed || c.outboxDirty.Swap(false) {
		c.loadOutboxIndex(dir)
	}
	var acked []string
	c.deliveryMu.Lock()
	for _, it := range c.outboxItems {
		if c.deliveries[it.id] {
			acked = append(acked, it.id)
			delete(c.deliveries, it.id)
		}
	}
	c.deliveryMu.Unlock()

	if len(acked) > 0 {
		ackSet := make(map[string]struct{}, len(acked))
		for _, id := range acked {
			ackSet[id] = struct{}{}
		}
		kept := c.outboxItems[:0]
		for _, it := range c.outboxItems {
			if _, ok := ackSet[it.id]; ok {
				_ = userfs.Remove(filepath.Join(dir, it.name))
				c.outboxTotalBytes -= it.size
				continue
			}
			kept = append(kept, it)
		}
		c.outboxItems = kept
	}

	var dropped int
	var droppedIDs []string
	now := time.Now()
	idx := 0
	for idx < len(c.outboxItems) {
		remaining := len(c.outboxItems) - idx
		f := c.outboxItems[idx]
		if remaining < maxOutboxEvents && c.outboxTotalBytes+int64(adding) <= maxOutboxBytes && now.Sub(f.at) <= maxSpoolAge {
			break
		}
		_ = userfs.Remove(filepath.Join(dir, f.name))
		c.outboxTotalBytes -= f.size
		dropped++
		droppedIDs = append(droppedIDs, f.id)
		idx++
	}
	if idx > 0 {
		c.outboxItems = append(c.outboxItems[:0], c.outboxItems[idx:]...)
	}
	if dropped > 0 {
		c.deliveryMu.Lock()
		c.queueDrops += uint64(dropped)
		for _, id := range droppedIDs {
			delete(c.deliveries, id)
		}
		c.deliveryMu.Unlock()
	}
}

func validEventID(id string) bool {
	return coreanalytics.ValidEventID(id)
}

// knownEvents are all the events masir can send. docs/telemetry.md describes each one.
var knownEvents = map[string]bool{
	"analytics_disabled":          true,
	"analytics_enabled":           true,
	"cli_panic":                   true,
	"connectivity_summary":        true,
	"daemon_error":                true,
	"daemon_panic":                true,
	"daemon_start_failed":         true,
	"daemon_started":              true,
	"daemon_stopped":              true,
	"gui_panic":                   true,
	"operation_finished":          true,
	"operation_started":           true,
	"power_changed":               true,
	"power_changed_failed":        true,
	"proxy_selected":              true,
	"release_check_finished":      true,
	"release_check_started":       true,
	"routing_mode_changed_failed": true,
	"rpc_failed":                  true,
	"rule_added":                  true,
	"rule_altered":                true,
	"rule_moved":                  true,
	"rule_removed":                true,
	"self_update_finished":        true,
	"subscription_added":          true,
	"subscription_altered":        true,
	"subscription_removed":        true,
	"tun_changed":                 true,
	"tun_failed":                  true,
	"update_applied":              true,
	"update_attempt_finished":     true,
	"update_checked":              true,
	"update_finished":             true,
	"update_ignored":              true,
	"update_paused":               true,
	"update_resumed":              true,
	"update_started":              true,
	"update_stopped":              true,
	"update_verified":             true,
	"xray_apply_failed":           true,
	"xray_started":                true,
	"xray_stopped":                true,
}

func knownEvent(event string) bool { return knownEvents[event] }

// DeliveryStats exposes bounded local diagnostics, not another telemetry event.
func (c *Client) DeliveryStats() (failures, drops uint64) {
	c.deliveryMu.Lock()
	defer c.deliveryMu.Unlock()
	return c.deliveryFailures, c.queueDrops
}
