package analytics

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	Dir     string // config directory, for the install ID and spool
	Version string
	Enabled bool // the user's analytics setting
	Proxy   Proxy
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
	desired          bool // the user's setting: on, once the notice has been shown
	enabled          bool // the PostHog client is open
	api              enqueuer
	outboxReady      bool
	outboxIndexed    bool
	outboxItems      []outboxItem
	outboxTotalBytes int64
}

// newPostHog is a variable so tests can substitute a fake without a network.
var newPostHog = func(key string, cfg posthog.Config) (enqueuer, error) {
	return posthog.NewWithConfig(key, cfg)
}

// New loads the install ID and opens the PostHog client when analytics is enabled.
// A missing key, DO_NOT_TRACK, MASIR_ANALYTICS=off, or a development build disables it.
func New(opts Options) *Client {
	c := &Client{dir: opts.Dir, version: opts.Version, proxy: opts.Proxy, runID: coreanalytics.EventID(), desired: opts.Enabled}
	if id, err := installID(opts.Dir); err == nil {
		c.installID = id
	}
	c.sync() // stays a no-op on failure; analytics must never break the daemon
	return c
}

// sync opens the PostHog client once analytics is wanted and allowed. The daemon can
// start long before the user's first interactive command, so this runs again whenever
// an event arrives: nothing is sent until a client has shown the notice.
func (c *Client) sync() {
	c.mu.Lock()
	pending := c.desired && !c.enabled
	c.mu.Unlock()
	if pending && c.canEnable() {
		_ = c.open()
	}
}

func (c *Client) canEnable() bool {
	if os.Getenv("DO_NOT_TRACK") != "" && os.Getenv("DO_NOT_TRACK") != "0" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MASIR_ANALYTICS"))) {
	case "off", "0", "false", "no":
		return false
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
	c.mu.Lock()
	id := c.installID
	c.mu.Unlock()
	if id == "" {
		return false
	}
	return coreanalytics.NoticeShown(c.dir)
}

func (c *Client) open() error {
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
		Transport:       newTransport(c.proxy),
		Logger:          silentLogger{},
	})
	if err != nil {
		log.Printf("analytics disabled: %v", err)
		return err
	}
	c.mu.Lock()
	if c.enabled || !c.desired { // another caller opened it first, or opt-out won
		c.mu.Unlock()
		_ = client.Close()
		return nil
	}
	c.api, c.enabled = client, true
	c.mu.Unlock()
	return nil
}

// Enabled reports whether events are currently sent.
func (c *Client) Enabled() bool {
	c.sync()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.enabled
}

// SetEnabled turns analytics on or off. Turning it off flushes and closes the client.
func (c *Client) SetEnabled(on bool) {
	c.mu.Lock()
	c.desired = on
	if on {
		// A fresh ID if the last opt-out deleted it.
		if id, err := installID(c.dir); err == nil {
			c.installID = id
		}
		// Turning it on is as good as having read the notice.
		_ = userfs.MkdirAll(filepath.Dir(coreanalytics.NoticePath(c.dir)))
		_ = userfs.Write(coreanalytics.NoticePath(c.dir), []byte("shown\n"))
	}
	c.mu.Unlock()
	if on {
		c.sync()
		return
	}
	c.FlushAndClose()
	c.clearSpool()
	_ = userfs.RemoveAll(filepath.Join(c.dir, outboxDir))
	_ = userfs.Remove(filepath.Join(c.dir, pendingUpdateFile))
	_ = userfs.Remove(filepath.Join(c.dir, identityFile)) // opting out forgets the install ID
	c.mu.Lock()
	c.outboxReady = false
	c.outboxIndexed = false
	c.outboxItems = nil
	c.outboxTotalBytes = 0
	c.mu.Unlock()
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
	if event == "" {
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
// unexpected ones also keep a scrubbed message.
func (c *Client) TrackError(event string, err error, props map[string]any, unexpected bool) {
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
	if unexpected {
		props["error_message"] = sanitized
	}
	c.Track(event, props)
	if unexpected && (strings.Contains(event, "panic") || kind == "other" || kind == "internal") {
		c.trackException(event, err, props)
	}
}

// FlushAndClose sends what is queued and stops the client. Safe to call repeatedly.
func (c *Client) FlushAndClose() {
	c.mu.Lock()
	client := c.api
	c.api, c.enabled, c.desired = nil, false, false
	c.mu.Unlock()
	if client != nil {
		_ = client.Close()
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
