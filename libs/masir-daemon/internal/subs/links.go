package subs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/sharelink"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/xray"
)

const maxSharedLinks = 1000

// outboundsFromLinks turns pasted share links into the list of Xray outbounds they
// describe, one link a line. skipped counts lines that aren't usable links.
func outboundsFromLinks(ctx context.Context, text string) (doc []json.RawMessage, skipped int, err error) {
	if !strings.Contains(text, "://") {
		decoded, err := decodeBase64(text)
		if err != nil || !strings.Contains(decoded, "://") {
			return nil, 0, fmt.Errorf("this is neither a share link nor Xray JSON: %w", ErrInvalid)
		}
		text = decoded
	}
	var links []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			links = append(links, line)
		}
	}
	if len(links) == 0 {
		return nil, 0, fmt.Errorf("there is no share link in this text: %w", ErrInvalid)
	}
	if len(links) > maxSharedLinks {
		return nil, 0, fmt.Errorf("these are %d links, and %d can be added at once: %w", len(links), maxSharedLinks, ErrInvalid)
	}
	codec, err := sharelink.Open(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer codec.Close()
	var firstErr error
	for _, link := range links {
		raw, err := codec.Parse(ctx, link)
		if refused := (*sharelink.RefusedError)(nil); errors.As(err, &refused) {
			if low := strings.ToLower(link); strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
				err = errors.New("this is a subscription link, not a server's share link")
			}
			if skipped++; firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err != nil {
			return nil, 0, err // the parser itself failed, so the rest would too
		}
		if raw, err = tidyParsed(raw); err != nil {
			return nil, 0, err
		}
		doc = append(doc, raw)
	}
	if len(doc) == 0 {
		return nil, skipped, asInvalid(firstErr)
	}
	return doc, skipped, nil
}

// tidyParsed drops the transport's second name. Xray prefers "method" to "network", so
// keeping both would make a later edit of the familiar one do nothing.
func tidyParsed(raw json.RawMessage) (json.RawMessage, error) {
	o, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	if stream, ok := o["streamSettings"].(map[string]any); ok && stream["network"] != nil {
		delete(stream, "method")
	}
	return json.Marshal(o)
}

var (
	errLinkSeveral = fmt.Errorf("it combines several servers, and a share link holds only one: %w", ErrInvalid)
	errLinkChain   = fmt.Errorf("it connects through another outbound, which a share link can't hold: %w", ErrInvalid)
	errLinkLoses   = fmt.Errorf("a share link can't hold all of its settings: %w", ErrInvalid)
)

// ShareLink returns c's share link, or an error when a link couldn't describe the same
// server: a link that quietly connects differently is worse than none.
func ShareLink(ctx context.Context, c Config) (string, error) {
	main := c.Outbound
	if c.Profile != nil {
		var err error
		if main, err = c.Profile.onlyServer(); err != nil {
			return "", err
		}
	}
	o, err := decodeObject(main)
	if err != nil {
		return "", err
	}
	if err := flattenForLink(o); err != nil {
		return "", err
	}
	want, err := describe(o)
	if err != nil {
		return "", err
	}
	o["tag"] = c.Name
	if stream, ok := o["streamSettings"].(map[string]any); ok {
		stream["method"] = stream["network"] // the only name the generator reads
	}
	doc, err := json.Marshal(o)
	if err != nil {
		return "", err
	}
	codec, err := sharelink.Open(ctx)
	if err != nil {
		return "", err
	}
	defer codec.Close()
	link, err := codec.Generate(ctx, doc)
	if refused := (*sharelink.RefusedError)(nil); errors.As(err, &refused) {
		return "", fmt.Errorf("there is no kind of share link for this server: %w", ErrInvalid)
	}
	if err != nil {
		return "", err
	}

	// Read the link back and compare what Xray would run.
	raw, err := codec.Parse(ctx, link)
	if refused := (*sharelink.RefusedError)(nil); errors.As(err, &refused) {
		return "", errLinkLoses
	}
	if err != nil {
		return "", err
	}
	back, err := decodeObject(raw)
	if err != nil {
		return "", err
	}
	if err := flattenForLink(back); err != nil {
		return "", err
	}
	if got, err := describe(back); err != nil || !bytes.Equal(got, want) {
		return "", errLinkLoses
	}
	return link, nil
}

// onlyServer is the outbound of a config that has one server and connects to it directly.
func (p *OutboundProfile) onlyServer() (json.RawMessage, error) {
	outs := make([]map[string]json.RawMessage, len(p.Outbounds))
	servers := 0
	for i, raw := range p.Outbounds {
		if err := json.Unmarshal(raw, &outs[i]); err != nil {
			return nil, err
		}
		if !utilityProtocols[str(outs[i]["protocol"])] {
			servers++
		}
	}
	main := pickMainOutbound(outs)
	if main == nil {
		return nil, errLinkSeveral
	}
	if refs, err := dialerTargets(main); err != nil || len(refs) > 0 {
		return nil, errLinkChain
	}
	if servers != 1 || p.DefaultBalancer != "" {
		return nil, errLinkSeveral
	}
	return json.Marshal(main)
}

func describe(o map[string]any) ([]byte, error) {
	raw, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	return xray.DescribeOutbound(raw)
}

func decodeObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var o map[string]any
	if err := dec.Decode(&o); err != nil {
		return nil, err
	}
	if o == nil {
		return nil, errors.New("not a JSON object")
	}
	return o, nil
}

// flattenForLink rewrites an outbound into the one shape the link generator reads: the
// server's fields directly in settings, and one spelling of each transport. It drops
// what only tunes this device's end (mux, socket options, keepalives) and writes out
// Xray's defaults, so that two spellings of the same server compare equal.
func flattenForLink(o map[string]any) error {
	respell(o, "protocol", "settings", "streamSettings")
	for key := range o {
		if key != "protocol" && key != "settings" && key != "streamSettings" {
			delete(o, key)
		}
	}
	protocol, _ := o["protocol"].(string)
	protocol = strings.ToLower(protocol)
	o["protocol"] = protocol
	settings, err := flattenServer(object(o, "settings"))
	if err != nil {
		return err
	}
	o["settings"] = settings
	address, _ := settings["address"].(string)
	address = strings.TrimSuffix(strings.TrimPrefix(address, "["), "]")
	if address != "" {
		settings["address"] = address
	}
	switch protocol {
	case "vless":
		setDefault(settings, "encryption", "none")
	case "vmess":
		setDefault(settings, "security", "auto")
	case "shadowsocks":
		if method, ok := settings["method"].(string); ok {
			settings["method"] = strings.ToLower(method)
		}
	case "wireguard":
		delete(o, "streamSettings") // it has its own transport
		return nil
	}
	flattenStream(object(o, "streamSettings"), address)
	return nil
}

func flattenServer(settings map[string]any) (map[string]any, error) {
	respell(settings, "vnext", "servers", "users", "address", "port", "id", "password", "method", "encryption", "flow", "security", "user", "pass", "level", "email", "alterId")
	for _, list := range []string{"vnext", "servers", "users"} {
		entries, ok := settings[list].([]any)
		if !ok {
			continue
		}
		delete(settings, list)
		if len(entries) > 1 {
			return nil, errLinkSeveral
		}
		if len(entries) == 0 {
			continue
		}
		entry, ok := entries[0].(map[string]any)
		if !ok {
			return nil, errLinkLoses
		}
		inner, err := flattenServer(entry)
		if err != nil {
			return nil, err
		}
		for key, v := range inner {
			settings[key] = v
		}
	}
	for _, key := range []string{"level", "email", "alterId"} {
		delete(settings, key)
	}
	return settings, nil
}

var linkNetworks = map[string]string{
	"": "tcp", "raw": "tcp", "websocket": "ws", "splithttp": "xhttp", "mkcp": "kcp",
}

func flattenStream(stream map[string]any, address string) {
	respell(stream, "network", "method", "security", "finalmask", "sockopt",
		"tlsSettings", "realitySettings", "tcpSettings", "rawSettings", "wsSettings", "httpupgradeSettings",
		"xhttpSettings", "splithttpSettings", "kcpSettings", "grpcSettings", "hysteriaSettings", "masqueSettings", "xdriveSettings")
	delete(stream, "sockopt")
	network, _ := stream["network"].(string)
	if method, ok := stream["method"].(string); ok {
		network = method
	}
	delete(stream, "method")
	network = strings.ToLower(network)
	if plain, ok := linkNetworks[network]; ok {
		network = plain
	}
	stream["network"] = network
	// Xray reads the newer name first.
	for newer, older := range map[string]string{"rawSettings": "tcpSettings", "splithttpSettings": "xhttpSettings"} {
		if v, ok := stream[newer]; ok {
			if newer == "rawSettings" || stream[older] == nil {
				stream[older] = v
			}
			delete(stream, newer)
		}
	}
	// Settings of transports that aren't in use have no effect.
	own := map[string]string{"tcp": "tcpSettings", "ws": "wsSettings", "httpupgrade": "httpupgradeSettings", "xhttp": "xhttpSettings", "kcp": "kcpSettings", "grpc": "grpcSettings", "hysteria": "hysteriaSettings", "masque": "masqueSettings", "xdrive": "xdriveSettings"}
	for name, key := range own {
		if name != network {
			delete(stream, key)
		}
	}
	switch network {
	case "tcp":
		tcp := object(stream, "tcpSettings")
		respell(tcp, "header")
		header := object(tcp, "header")
		respell(header, "type", "request")
		if kind, _ := header["type"].(string); kind == "" || strings.EqualFold(kind, "none") {
			tcp["header"] = map[string]any{"type": "none"}
		}
	case "ws", "httpupgrade":
		t := object(stream, own[network])
		respell(t, "host", "path", "headers")
		liftHost(t)
		setDefault(t, "path", "/")
	case "xhttp":
		t := object(stream, "xhttpSettings")
		respell(t, "host", "path", "mode", "headers", "extra")
		// A link holds the rest in "extra". Xray ignores the rest when extra is given.
		extra, given := t["extra"].(map[string]any)
		if !given {
			extra = map[string]any{}
		}
		for key, v := range t {
			switch key {
			case "host", "path", "mode", "extra":
				continue
			}
			if !given {
				extra[key] = v
			}
			delete(t, key)
		}
		delete(t, "extra")
		if len(extra) > 0 {
			t["extra"] = extra
		}
		setDefault(t, "path", "/")
		setDefault(t, "mode", "auto")
	case "grpc":
		t := object(stream, "grpcSettings")
		respell(t, "serviceName", "authority", "multiMode")
		keep(t, "serviceName", "authority", "multiMode")
	case "kcp":
		t := object(stream, "kcpSettings")
		respell(t, "mtu", "tti")
		keep(t, "mtu", "tti")
	}

	security, _ := stream["security"].(string)
	security = strings.ToLower(security)
	stream["security"] = security
	if security == "" {
		stream["security"] = "none"
	}
	for name, key := range map[string]string{"tls": "tlsSettings", "reality": "realitySettings"} {
		if name != security {
			delete(stream, key)
			continue
		}
		t := object(stream, key)
		respell(t, "serverName", "fingerprint", "alpn", "echConfigList", "verifyPeerCertByName", "pinnedPeerCertSha256", "publicKey", "password", "shortId", "spiderX", "mldsa65Verify")
		if name == "reality" && t["publicKey"] == nil && t["password"] != nil {
			t["publicKey"] = t["password"] // its newer name
			delete(t, "password")
		}
		// Written out, because a link without it is read as naming the transport's host.
		setDefault(t, "serverName", address)
	}
	if mask, ok := stream["finalmask"].(map[string]any); ok && len(mask) == 0 {
		delete(stream, "finalmask")
	}
}

// liftHost moves the older headers.Host to host, which Xray prefers.
func liftHost(t map[string]any) {
	headers, ok := t["headers"].(map[string]any)
	if !ok {
		return
	}
	for key, v := range headers {
		if strings.EqualFold(key, "host") {
			setDefault(t, "host", v)
			delete(headers, key)
		}
	}
	if len(headers) == 0 {
		delete(t, "headers")
	}
}

// respell gives known fields the spelling the generator reads; Xray ignores their case.
func respell(o map[string]any, names ...string) {
	for key, v := range o {
		for _, name := range names {
			if key != name && strings.EqualFold(key, name) {
				delete(o, key)
				if _, ok := o[name]; !ok {
					o[name] = v
				}
				break
			}
		}
	}
}

func object(o map[string]any, key string) map[string]any {
	v, ok := o[key].(map[string]any)
	if !ok {
		v = map[string]any{}
		o[key] = v
	}
	return v
}

func keep(o map[string]any, names ...string) {
	kept := make(map[string]any, len(names))
	for _, name := range names {
		if v, ok := o[name]; ok {
			kept[name] = v
		}
	}
	clear(o)
	for name, v := range kept {
		o[name] = v
	}
}

func setDefault(o map[string]any, key string, value any) {
	if v, ok := o[key]; !ok || v == nil || v == "" {
		o[key] = value
	}
}
