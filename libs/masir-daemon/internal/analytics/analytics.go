package analytics

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/posthog/posthog-go"

	coreanalytics "github.com/Gozargah/Masir/libs/masir-core/analytics"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/userfs"
)

// Build-time key. It is a public PostHog project token, not a secret API key.
var (
	apiKey = ""
	host   = "https://eu.i.posthog.com"
)

// Options configure the daemon's analytics client.
type Options struct {
	Dir        string // config directory, for the install ID and spool
	Version    string
	Enabled    bool // the user's analytics setting
	Proxy      Proxy
	DirectDial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// ErrorOptions makes message retention and exception emission explicit rather than
// inferring either from the error kind.
type ErrorOptions struct {
	UnexpectedMessage bool
	Exception         bool
}

type enqueuer interface {
	Enqueue(posthog.Message) error
	Close() error
}

type outboxItem struct {
	name string
	id   string
	size int64
	at   time.Time
}

// Client wraps PostHog. A nil or disabled client is safe to use: every method is a no-op.
type Client struct {
	transitionMu     sync.Mutex // serializes enable/disable/purge and sync
	deliveryMu       sync.Mutex
	deliveries       map[string]bool // false=in flight, true=acknowledged
	deliveryFailures uint64
	queueDrops       uint64
	mu               sync.Mutex
	dir              string
	version          string
	installID        string
	runID            string
	proxy            Proxy
	directDial       func(ctx context.Context, network, addr string) (net.Conn, error)
	desired          bool // the user's setting: on, once the notice has been shown
	enabled          bool // the PostHog client is open
	needsFreshID     bool // previous identity was forgotten; create a new one before enabling
	api              enqueuer
	gate             *gateTransport
	outboxReady      bool
	outboxIndexed    bool
	outboxDirty      atomic.Bool
	outboxItems      []outboxItem
	outboxTotalBytes int64
}

// newPostHog is a variable so tests can substitute a fake without a network.
var newPostHog = func(key string, cfg posthog.Config) (enqueuer, error) {
	return posthog.NewWithConfig(key, cfg)
}

// New loads the install ID and opens the PostHog client when analytics is enabled.
// A missing key, DO_NOT_TRACK, MASIR_ANALYTICS=off, or a development build disables it.
// No identity is created or loaded while disabled or before all gates allow sending.
func New(opts Options) *Client {
	c := &Client{dir: opts.Dir, version: opts.Version, proxy: opts.Proxy, directDial: opts.DirectDial, runID: coreanalytics.EventID(), desired: opts.Enabled}
	if explicitEnvOptOut() || !opts.Enabled {
		c.needsFreshID = true
		c.purgeDurable()
		return c
	}
	c.sync() // stays a no-op on failure; analytics must never break the daemon
	return c
}

func explicitEnvOptOut() bool {
	if v := os.Getenv("DO_NOT_TRACK"); v != "" && v != "0" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MASIR_ANALYTICS"))) {
	case "off", "0", "false", "no":
		return true
	}
	return false
}

// sync opens the PostHog client once analytics is wanted and allowed. The daemon can
// start long before the user's first interactive command, so this runs again whenever
// an event arrives: nothing is sent until a client has shown the notice.
func (c *Client) sync() {
	c.mu.Lock()
	pending := c.desired && !c.enabled
	c.mu.Unlock()
	if !pending {
		return
	}
	c.transitionMu.Lock()
	defer c.transitionMu.Unlock()
	c.syncLocked()
}

func (c *Client) policyAllowed() bool {
	if explicitEnvOptOut() || c.dir == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MASIR_ANALYTICS"))) {
	case "on", "1", "true", "yes":
		// Explicit on overrides the development-build guard below.
	default:
		if c.version == "dev" {
			return false
		}
	}
	if key := projectKey(); key == "" {
		return false
	}
	return coreanalytics.NoticeShownWith(userfs.ReadFile, c.dir)
}

func (c *Client) ensureIdentity() (string, error) {
	c.mu.Lock()
	id, fresh := c.installID, c.needsFreshID
	c.mu.Unlock()
	if !fresh && id != "" {
		return id, nil
	}
	if c.dir == "" {
		return "", errors.New("analytics config dir unavailable")
	}
	path := filepath.Join(c.dir, identityFile)
	if fresh {
		// Never reuse an identity that opt-out tried to forget.
		if err := userfs.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	newID, err := installID(c.dir)
	if err != nil {
		return "", err
	}
	if newID == "" {
		return "", errors.New("analytics install ID unavailable")
	}
	c.mu.Lock()
	c.installID = newID
	c.needsFreshID = false
	c.mu.Unlock()
	return newID, nil
}

func (c *Client) syncLocked() {
	c.mu.Lock()
	if c.enabled || !c.desired {
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	if explicitEnvOptOut() {
		c.mu.Lock()
		active := c.enabled || c.api != nil || c.installID != "" || c.gate != nil || c.outboxReady || c.outboxIndexed
		c.mu.Unlock()
		if active {
			c.disableLocked(true, false)
		}
		return
	}
	if !c.policyAllowed() {
		return
	}
	id, err := c.ensureIdentity()
	if err != nil {
		log.Printf("analytics disabled: %v", err)
		return
	}
	gate := newGateTransport(newTransport(c.proxy, c.directDial))
	client, err := newPostHog(projectKey(), posthog.Config{
		Endpoint:        endpoint(),
		Callback:        c,
		Interval:        15 * time.Second,
		BatchSize:       20,
		MaxQueueSize:    500,
		ShutdownTimeout: 2 * time.Second,
		MaxRetries:      posthog.Ptr(1),
		DisableGeoIP:    posthog.Ptr(true),
		IsServer:        posthog.Ptr(false),
		Compression:     posthog.CompressionGzip,
		Transport:       gate,
		Logger:          silentLogger{},
	})
	if err != nil {
		gate.block()
		log.Printf("analytics disabled: %v", err)
		return
	}
	c.mu.Lock()
	if c.enabled || !c.desired {
		c.mu.Unlock()
		gate.block()
		_ = client.Close()
		return
	}
	c.api, c.gate, c.enabled, c.installID = client, gate, true, id
	c.mu.Unlock()
}

// Enabled reports whether events are currently sent.
func (c *Client) Enabled() bool {
	c.sync()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled
}

// SetEnabled turns analytics on or off. Turning it off blocks the transport and drops
// queued and durable telemetry before closing the SDK; it must never flush on opt-out.
func (c *Client) SetEnabled(on bool) {
	c.transitionMu.Lock()
	defer c.transitionMu.Unlock()
	if !on {
		c.disableLocked(true, true)
		return
	}
	c.mu.Lock()
	c.desired = true
	c.mu.Unlock()
	if c.dir == "" {
		return
	}
	marker := coreanalytics.NoticePath(c.dir)
	if userfs.MkdirAll(filepath.Dir(marker)) != nil {
		return
	}
	if userfs.Write(marker, []byte("shown\n")) != nil {
		return
	}
	c.syncLocked()
}

// disableLocked drops queues, durable spool/outbox/identity and deliveries before
// closing the SDK. Caller holds transitionMu. The SDK is closed only after its
// transport is blocked, so a drain during Close cannot reach the network.
func (c *Client) disableLocked(closeClient, optOut bool) {
	c.mu.Lock()
	if optOut {
		c.desired = false
	}
	client, gate := c.api, c.gate
	c.api, c.gate, c.enabled = nil, nil, false
	c.installID = ""
	c.needsFreshID = true
	c.outboxReady = false
	c.outboxIndexed = false
	c.outboxDirty.Store(false)
	c.outboxItems = nil
	c.outboxTotalBytes = 0
	if gate != nil {
		gate.block()
	}
	c.mu.Unlock()
	c.clearDeliveries()
	c.purgeDurable()
	if closeClient && client != nil {
		_ = client.Close()
	}
	if client != nil {
		c.clearDeliveries()
	}
}

func (c *Client) clearDeliveries() {
	c.deliveryMu.Lock()
	c.deliveries = nil
	c.deliveryMu.Unlock()
}

func (c *Client) purgeDurable() {
	if c.dir == "" {
		return
	}
	c.clearSpool()
	_ = userfs.RemoveAll(filepath.Join(c.dir, outboxDir))
	_ = userfs.Remove(filepath.Join(c.dir, pendingUpdateFile))
	_ = userfs.Remove(filepath.Join(c.dir, identityFile))
}

// Track records one anonymous event. Person profiles are explicitly disabled.
func (c *Client) Track(event string, props map[string]any) {
	c.trackAt(event, props, time.Time{})
}

// TrackAt records an event that happened at ts, e.g. after draining the spool.
func (c *Client) TrackAt(event string, props map[string]any, ts time.Time) {
	c.trackAt(event, props, ts)
}

func (c *Client) trackAt(event string, props map[string]any, ts time.Time) bool {
	if event == "" || event == "analytics_disabled" {
		return false
	}
	c.sync()
	c.mu.Lock()
	client, enabled, id := c.api, c.enabled, c.installID
	c.mu.Unlock()
	if !enabled || client == nil {
		return false
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	p := posthog.NewProperties()
	for k, v := range coreanalytics.Properties(props) {
		p.Set(k, v)
	}
	// Timezone is daemon-generated context, not an arbitrary client property.
	if tz, _ := props["$timezone"].(string); tz != "" {
		p.Set("$timezone", coreanalytics.SanitizeMessage(tz))
	}
	p.Set("schema_version", coreanalytics.SchemaVersion)
	p.Set("component", "daemon")
	if _, ok := p["source"]; !ok {
		p.Set("source", "daemon")
	}
	p.Set("app_version", c.version)
	p.Set("process_run_id", c.runID)
	p.Set("$process_person_profile", false)
	uuid, _ := props["event_id"].(string)
	if !validEventID(uuid) {
		uuid = coreanalytics.EventID()
	}
	return c.enqueue(posthog.Capture{
		Uuid:       uuid,
		DistinctId: id,
		Event:      event,
		Timestamp:  ts,
		Properties: p,
	})
}

// TrackError records a failure. Expected failures keep only the kind and fingerprint;
// unexpected ones keep a scrubbed message and emit a native exception.
func (c *Client) TrackError(event string, err error, props map[string]any, unexpected bool) {
	c.TrackErrorWithOptions(event, err, props, ErrorOptions{UnexpectedMessage: unexpected, Exception: unexpected})
}

// TrackErrorWithOptions records a failure with explicit message and exception choices.
func (c *Client) TrackErrorWithOptions(event string, err error, props map[string]any, opts ErrorOptions) {
	if err == nil {
		return
	}
	if props == nil {
		props = map[string]any{}
	}
	kind := ErrorKind(err)
	sanitized := coreanalytics.SanitizeMessage(err.Error())
	props["success"] = false
	props["outcome"] = "failure"
	props["error_kind"] = kind
	props["error_fingerprint"] = coreanalytics.Fingerprint(sanitized)
	if code := GRPCCode(err); code != "" {
		props["grpc_code"] = code
	}
	if reason := ErrorReason(err); reason != "" {
		props["error_reason"] = reason
	}
	if props["error_reason"] == nil {
		props["error_reason"] = kind
	}
	if code := HTTPStatus(err); code != 0 {
		props["http_status"] = code
	}
	if opts.UnexpectedMessage {
		props["error_message"] = sanitized
	}
	c.Track(event, props)
	if opts.Exception {
		c.trackException(event, err, props)
	}
}

// FlushAndClose sends what is queued and stops the client for daemon shutdown.
// Safe to call repeatedly. Explicit opt-out uses SetEnabled(false) instead.
func (c *Client) FlushAndClose() {
	c.transitionMu.Lock()
	defer c.transitionMu.Unlock()
	c.mu.Lock()
	client, gate := c.api, c.gate
	c.api, c.gate, c.enabled, c.desired = nil, nil, false, false
	c.mu.Unlock()
	if client != nil {
		_ = client.Close()
	}
	if gate != nil {
		gate.block()
	}
}

func projectKey() string {
	if v := strings.TrimSpace(os.Getenv("MASIR_POSTHOG_KEY")); v != "" {
		return v
	}
	return strings.TrimSpace(apiKey)
}

func endpoint() string {
	if v := strings.TrimSpace(os.Getenv("MASIR_POSTHOG_HOST")); v != "" {
		return v
	}
	if strings.TrimSpace(host) != "" {
		return strings.TrimSpace(host)
	}
	return "https://eu.i.posthog.com"
}

type silentLogger struct{}

func (silentLogger) Debugf(string, ...interface{}) {}
func (silentLogger) Logf(string, ...interface{})   {}
func (silentLogger) Warnf(string, ...interface{})  {}
func (silentLogger) Errorf(string, ...interface{}) {}
