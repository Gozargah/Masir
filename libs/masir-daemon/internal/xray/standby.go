package xray

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// standby is an Xray built ahead of time and not started: nothing listens, there is no
// TUN, and nothing is dialed. Building the routing tables from the geo data is most of
// what a start takes, so it is done while masir is off, before anyone is waiting.
type standby struct {
	key  string
	inst *instance
}

// Prepare builds the instance that Apply(p) would, for the next start to use. It does
// nothing while Xray runs, and a start with any other config or geo data ignores it.
func (c *Core) Prepare(p *Profile) error {
	c.prepareMu.Lock()
	defer c.prepareMu.Unlock()
	// Shared with readers, so status still answers. A start waits, and then has it ready.
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.inst != nil {
		return nil
	}
	raw, err := p.bootstrap()
	if err != nil {
		return err
	}
	if p.buildsDevice() {
		return nil
	}
	key := c.standbyKey(raw)
	if key == "" || c.standby != nil && c.standby.key == key {
		return nil
	}
	c.dropStandby()
	cfg, err := loadConfig(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("xray config: %w", err)
	}
	inst, err := newInstance(cfg)
	if err != nil {
		return err
	}
	if c.standbyKey(raw) != key { // the geo files changed while they were read
		return inst.Close()
	}
	c.standby = &standby{key: key, inst: inst}
	return nil
}

// buildsDevice reports a WireGuard inbound or outbound. Xray makes its network device when
// it builds the handler, not when it starts it: on Linux a kernel interface, with its
// addresses and rules, that must not exist while masir is off. One that asks for Xray's own
// stack, as the exit hop does, makes nothing outside this process.
func (p *Profile) buildsDevice() bool {
	for _, handler := range slices.Concat(p.inbounds, p.outbounds) {
		var h struct {
			Protocol string `json:"protocol"`
			Settings struct {
				NoKernelTun bool `json:"noKernelTun"`
			} `json:"settings"`
		}
		if json.Unmarshal(handler.JSON, &h) != nil || strings.EqualFold(h.Protocol, "wireguard") && !h.Settings.NoKernelTun {
			return true
		}
	}
	return false
}

// takeStandby returns the prepared instance if it is the one raw describes, and forgets
// it either way. Expects c.mu held for writing.
func (c *Core) takeStandby(raw []byte) *instance {
	if c.standby == nil {
		return nil
	}
	if c.standby.key != c.standbyKey(raw) {
		c.dropStandby()
		return nil
	}
	inst := c.standby.inst
	c.standby = nil
	return inst
}

// dropStandby closes the prepared instance, which also closes its log file. Expects c.mu
// held for writing, or prepareMu together with c.mu for reading.
func (c *Core) dropStandby() {
	if c.standby != nil {
		_ = c.standby.inst.Close()
		c.standby = nil
	}
}

// namesLocalFile reports a config that names a certificate, a key or another local file.
// Xray reads those when it is built, and a renewed one must be read by the next start.
func namesLocalFile(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if _, ok := localFileKeys[strings.ToLower(k)]; ok || isFileRule(k) || namesLocalFile(child) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(t, namesLocalFile)
	case string:
		return isFileRule(t)
	}
	return false
}

// isFileRule reports a rule that takes its addresses or domains from a file of its own,
// like "ext:custom.dat:code". Xray lets "!" negate one, and a string hold several.
func isFileRule(s string) bool {
	for rule := range strings.SplitSeq(s, ",") {
		rule = strings.TrimLeft(rule, "! ")
		for _, prefix := range []string{"ext:", "ext-ip:", "ext-domain:", "ext-site:"} {
			if strings.HasPrefix(rule, prefix) {
				return true
			}
		}
	}
	return false
}

// standbyKey names everything an instance is built from: the config and the geo files.
// It is empty for a config that reads other files, which could change unnoticed.
func (c *Core) standbyKey(raw []byte) string {
	var config any
	if json.Unmarshal(raw, &config) != nil || namesLocalFile(config) {
		return ""
	}
	key := string(raw)
	for _, name := range []string{"geoip.dat", "geosite.dat"} {
		if fi, err := os.Stat(filepath.Join(c.assetDir, name)); err == nil {
			key += fmt.Sprintf("\n%s %d %d", name, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return key
}
