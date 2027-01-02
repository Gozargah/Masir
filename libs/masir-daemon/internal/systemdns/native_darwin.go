package systemdns

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/Gozargah/Masir/libs/masir-daemon/internal/steps"
	"github.com/ebitengine/purego"
)

// All references are CoreFoundation objects, never Go pointers retained by C.
// Frameworks remain loaded for the lifetime of the process. This works in the
// CGO_ENABLED=0 CLI and the desktop's bundled daemon alike.
type native struct {
	release            func(uintptr)
	stringCreate       func(uintptr, string, uint32) uintptr
	stringLength       func(uintptr) int64
	stringGet          func(uintptr, []byte, int64, uint32) bool
	arrayCreate        func(uintptr, int64, uintptr) uintptr
	arrayAppend        func(uintptr, uintptr)
	arrayCount         func(uintptr) int64
	arrayGet           func(uintptr, int64) uintptr
	dictCopy           func(uintptr, int64, uintptr) uintptr
	dictCreate         func(uintptr, int64, uintptr, uintptr) uintptr
	dictGet            func(uintptr, uintptr) uintptr
	dictSet            func(uintptr, uintptr, uintptr)
	dictRemove         func(uintptr, uintptr)
	dictCount          func(uintptr) int64
	prefsCreate        func(uintptr, uintptr, uintptr) uintptr
	prefsLock          func(uintptr, bool) bool
	prefsUnlock        func(uintptr) bool
	prefsCommit        func(uintptr) bool
	prefsApply         func(uintptr) bool
	prefsSync          func(uintptr)
	servicesCopy       func(uintptr) uintptr
	currentSet         func(uintptr) uintptr
	setServices        func(uintptr) uintptr
	serviceID          func(uintptr) uintptr
	serviceEnabled     func(uintptr) bool
	serviceInterface   func(uintptr) uintptr
	serviceAddProto    func(uintptr, uintptr) bool
	serviceRemoveProto func(uintptr, uintptr) bool
	interfaceType      func(uintptr) uintptr
	interfaceSub       func(uintptr) uintptr
	interfaceProtos    func(uintptr) uintptr
	protocolGet        func(uintptr, uintptr) uintptr
	protocolConfig     func(uintptr) uintptr
	protocolSet        func(uintptr, uintptr) bool
	protocolEnabled    func(uintptr) bool
	protocolSetEnabled func(uintptr, bool) bool
	storeCreate        func(uintptr, uintptr, uintptr, uintptr) uintptr
	storeNotify        func(uintptr, uintptr, uintptr) bool
	storeSource        func(uintptr, uintptr, int64) uintptr
	storeKeys          func(uintptr, uintptr) uintptr
	storeValue         func(uintptr, uintptr) uintptr
	loopCurrent        func() uintptr
	loopAdd            func(uintptr, uintptr, uintptr)
	loopRunMode        func(uintptr, float64, bool) int32
	loopStop           func(uintptr)
	loopRemove         func(uintptr, uintptr, uintptr)
	scError            func() int32
	arrayCallbacks     uintptr
	keyCallbacks       uintptr
	valueCallbacks     uintptr
}

var nativeOnce sync.Once
var nativeAPI *native
var nativeErr error
var watchers sync.Map // SCDynamicStoreRef -> chan<- struct{}
var notifyCallback uintptr

func newNative() (*native, error) {
	nativeOnce.Do(func() { nativeAPI, nativeErr = loadNative() })
	return nativeAPI, nativeErr
}

func loadNative() (*native, error) {
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	sc, err := purego.Dlopen("/System/Library/Frameworks/SystemConfiguration.framework/SystemConfiguration", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	n := new(native)
	for _, lib := range []struct {
		handle uintptr
		funcs  map[string]any
	}{
		{cf, map[string]any{
			"CFRelease": &n.release, "CFStringCreateWithCString": &n.stringCreate,
			"CFStringGetLength": &n.stringLength, "CFStringGetCString": &n.stringGet,
			"CFArrayCreateMutable": &n.arrayCreate, "CFArrayAppendValue": &n.arrayAppend,
			"CFArrayGetCount": &n.arrayCount, "CFArrayGetValueAtIndex": &n.arrayGet,
			"CFDictionaryCreateMutableCopy": &n.dictCopy, "CFDictionaryCreateMutable": &n.dictCreate,
			"CFDictionaryGetValue": &n.dictGet, "CFDictionarySetValue": &n.dictSet,
			"CFDictionaryRemoveValue": &n.dictRemove, "CFDictionaryGetCount": &n.dictCount,
			"CFRunLoopGetCurrent": &n.loopCurrent, "CFRunLoopAddSource": &n.loopAdd,
			"CFRunLoopRunInMode": &n.loopRunMode, "CFRunLoopStop": &n.loopStop,
			"CFRunLoopRemoveSource": &n.loopRemove,
		}},
		{sc, map[string]any{
			"SCPreferencesCreate": &n.prefsCreate, "SCPreferencesLock": &n.prefsLock,
			"SCPreferencesUnlock": &n.prefsUnlock, "SCPreferencesCommitChanges": &n.prefsCommit,
			"SCPreferencesApplyChanges": &n.prefsApply, "SCPreferencesSynchronize": &n.prefsSync,
			"SCNetworkServiceCopyAll": &n.servicesCopy,
			"SCNetworkSetCopyCurrent": &n.currentSet, "SCNetworkSetCopyServices": &n.setServices,
			"SCNetworkServiceGetServiceID": &n.serviceID, "SCNetworkServiceGetEnabled": &n.serviceEnabled,
			"SCNetworkServiceGetInterface": &n.serviceInterface, "SCNetworkServiceAddProtocolType": &n.serviceAddProto,
			"SCNetworkServiceRemoveProtocolType":          &n.serviceRemoveProto,
			"SCNetworkInterfaceGetInterfaceType":          &n.interfaceType,
			"SCNetworkInterfaceGetInterface":              &n.interfaceSub,
			"SCNetworkInterfaceGetSupportedProtocolTypes": &n.interfaceProtos,
			"SCNetworkServiceCopyProtocol":                &n.protocolGet,
			"SCNetworkProtocolGetConfiguration":           &n.protocolConfig,
			"SCNetworkProtocolSetConfiguration":           &n.protocolSet,
			"SCNetworkProtocolGetEnabled":                 &n.protocolEnabled,
			"SCNetworkProtocolSetEnabled":                 &n.protocolSetEnabled,
			"SCDynamicStoreCreate":                        &n.storeCreate,
			"SCDynamicStoreSetNotificationKeys":           &n.storeNotify,
			"SCDynamicStoreCreateRunLoopSource":           &n.storeSource,
			"SCDynamicStoreCopyKeyList":                   &n.storeKeys,
			"SCDynamicStoreCopyValue":                     &n.storeValue,
			"SCError":                                     &n.scError,
		}},
	} {
		for name, target := range lib.funcs {
			addr, err := purego.Dlsym(lib.handle, name)
			if err != nil {
				return nil, err
			}
			purego.RegisterFunc(target, addr)
		}
	}
	for name, target := range map[string]*uintptr{
		"kCFTypeArrayCallBacks":           &n.arrayCallbacks,
		"kCFTypeDictionaryKeyCallBacks":   &n.keyCallbacks,
		"kCFTypeDictionaryValueCallBacks": &n.valueCallbacks,
	} {
		addr, err := purego.Dlsym(cf, name)
		if err != nil {
			return nil, err
		}
		*target = addr
	}
	notifyCallback = purego.NewCallback(func(store, keys, info uintptr) {
		if ch, ok := watchers.Load(store); ok {
			select {
			case ch.(chan<- struct{}) <- struct{}{}:
			default:
			}
		}
	})
	return n, nil
}

const utf8 = 0x08000100

func (n *native) str(s string) uintptr { return n.stringCreate(0, s, utf8) }
func (n *native) text(s uintptr) string {
	if s == 0 {
		return ""
	}
	buf := make([]byte, n.stringLength(s)*4+1)
	if !n.stringGet(s, buf, int64(len(buf)), utf8) {
		return ""
	}
	if i := bytes.IndexByte(buf, 0); i >= 0 {
		return string(buf[:i])
	}
	return ""
}
func (n *native) strings(a uintptr) []string {
	if a == 0 {
		return nil
	}
	var out []string
	for i := int64(0); i < n.arrayCount(a); i++ {
		out = append(out, n.text(n.arrayGet(a, i)))
	}
	return out
}
func (n *native) array(ss []string) uintptr {
	a := n.arrayCreate(0, 0, n.arrayCallbacks)
	for _, s := range ss {
		ref := n.str(s)
		n.arrayAppend(a, ref)
		n.release(ref)
	}
	return a
}
func (n *native) err(op string) error {
	return fmt.Errorf("%s: SystemConfiguration error %d", op, n.scError())
}

const (
	scStatusPrefsBusy = 3002
	scStatusStale     = 3005
)

func (n *native) lockPrefs(prefs uintptr) error {
	// Never wait indefinitely for another network configuration tool, but tolerate
	// brief lock contention with configd, airportd, or System Settings.
	deadline := time.Now().Add(2 * time.Second)
	for wait := 2 * time.Millisecond; ; wait = min(2*wait, 50*time.Millisecond) {
		if n.prefsLock(prefs, false) {
			return nil
		}
		code := n.scError()
		if (code != scStatusPrefsBusy && code != scStatusStale) || !time.Now().Before(deadline) {
			return fmt.Errorf("lock network preferences: SystemConfiguration error %d", code)
		}
		n.prefsSync(prefs)
		time.Sleep(wait)
	}
}

func isDirectPhysicalType(t string) bool {
	switch t {
	case "Ethernet", "IEEE80211", "WWAN", "Bluetooth", "FireWire", "Bond", "Bridge", "VLAN", "Modem", "Serial":
		return true
	}
	return false
}

// isPhysicalInterfaceTypes classifies the chain from SCNetworkInterfaceGetInterfaceType
// down through SCNetworkInterfaceGetInterface. Direct physical types match immediately;
// PPP matches only when layered over a physical interface (e.g. PPPoE), never over L2TP/PPTP/VPN.
func isPhysicalInterfaceTypes(types ...string) bool {
	if len(types) == 0 {
		return false
	}
	if isDirectPhysicalType(types[0]) {
		return true
	}
	if types[0] != "PPP" {
		return false
	}
	for _, t := range types[1:] {
		if isDirectPhysicalType(t) {
			return true
		}
		if t != "PPP" {
			return false
		}
	}
	return false
}

func (n *native) isPhysicalInterface(iface uintptr) bool {
	var types []string
	for cur, depth := iface, 0; cur != 0 && depth < 4; cur, depth = n.interfaceSub(cur), depth+1 {
		types = append(types, n.text(n.interfaceType(cur)))
	}
	return isPhysicalInterfaceTypes(types...)
}

func (n *native) supportsDNS(iface uintptr) bool {
	if iface == 0 {
		return false
	}
	for _, proto := range n.strings(n.interfaceProtos(iface)) {
		if proto == "DNS" {
			return true
		}
	}
	return false
}

func (n *native) setProtocolDNS(p, key uintptr, servers []string, enable bool) error {
	old := n.protocolConfig(p)
	var cfg uintptr
	if old != 0 {
		cfg = n.dictCopy(0, 0, old)
	} else {
		cfg = n.dictCreate(0, 0, n.keyCallbacks, n.valueCallbacks)
	}
	defer n.release(cfg)
	if len(servers) == 0 {
		n.dictRemove(cfg, key)
	} else {
		a := n.array(servers)
		n.dictSet(cfg, key, a)
		n.release(a)
	}
	value := cfg
	if n.dictCount(cfg) == 0 {
		value = 0
	}
	if !n.protocolSet(p, value) {
		return n.err("set service DNS")
	}
	if n.protocolEnabled(p) != enable {
		if !n.protocolSetEnabled(p, enable) {
			return n.err("set service DNS enabled")
		}
	}
	return nil
}

func (n *native) edit(ctx context.Context, fn func([]service, func(string, change) error) error) error {
	name := n.str("Masir TUN DNS")
	defer n.release(name)
	prefs := n.prefsCreate(0, name, 0)
	if prefs == 0 {
		return n.err("create preferences")
	}
	defer n.release(prefs)
	if err := n.lockPrefs(prefs); err != nil {
		return err
	}
	defer n.prefsUnlock(prefs)
	steps.Mark(ctx, "DNS lock")
	all := n.servicesCopy(prefs)
	if all == 0 {
		return n.err("enumerate network services")
	}
	defer n.release(all)
	current := n.currentSet(prefs)
	if current == 0 {
		return n.err("read current network location")
	}
	defer n.release(current)
	members := n.setServices(current)
	if members == 0 {
		return n.err("read network location services")
	}
	defer n.release(members)
	enabled := map[string]bool{}
	for i := int64(0); i < n.arrayCount(members); i++ {
		s := n.arrayGet(members, i)
		enabled[n.text(n.serviceID(s))] = n.serviceEnabled(s)
	}
	dnsType := n.str("DNS")
	defer n.release(dnsType)
	key := n.str("ServerAddresses")
	defer n.release(key)
	protocols := map[string]uintptr{}
	serviceRefs := map[string]uintptr{}
	defer func() {
		for _, p := range protocols {
			n.release(p)
		}
	}()
	var services []service
	for i := int64(0); i < n.arrayCount(all); i++ {
		s := n.arrayGet(all, i)
		id := n.text(n.serviceID(s))
		if id == "" {
			continue
		}
		// Looking an interface up asks the hardware registry, and preferences keep a
		// service for every adapter this Mac ever had: only ask for the ones in use.
		var iface uintptr
		if enabled[id] {
			iface = n.serviceInterface(s)
		}
		managed := n.isPhysicalInterface(iface)
		p := n.protocolGet(s, dnsType)
		if p == 0 {
			// Physical services on macOS can exist without a DNS protocol entity until
			// DNS is first configured; keep managed ones so we can add DNS on demand.
			if !managed || !n.supportsDNS(iface) {
				continue
			}
			serviceRefs[id] = s
			services = append(services, service{ID: id, Managed: true, Missing: true})
			continue
		}
		protocols[id] = p
		serviceRefs[id] = s
		disabled := !n.protocolEnabled(p)
		cfg := n.protocolConfig(p)
		var servers []string
		if cfg != 0 {
			servers = n.strings(n.dictGet(cfg, key))
		}
		services = append(services, service{ID: id, Servers: servers, Managed: managed, Disabled: disabled})
	}
	steps.Mark(ctx, "DNS services")
	changed := false
	err := fn(services, func(id string, c change) error {
		p := protocols[id]
		s := serviceRefs[id]
		if c.Remove {
			// The service had no DNS protocol before the override; removing ours
			// restores its exact previous shape.
			if p != 0 && !n.serviceRemoveProto(s, dnsType) {
				return n.err("remove service DNS protocol")
			}
			changed = true
			return nil
		}
		if p == 0 {
			if len(c.Servers) == 0 && c.Enabled {
				return nil // already automatic with no DNS entity; nothing to restore
			}
			if s == 0 {
				return fmt.Errorf("DNS service %s disappeared", id)
			}
			// The add also reports false when the protocol appeared since enumeration,
			// so let the copy below decide whether there is anything to configure.
			n.serviceAddProto(s, dnsType)
			if p = n.protocolGet(s, dnsType); p == 0 {
				return n.err("add service DNS protocol")
			}
			protocols[id] = p
		}
		if err := n.setProtocolDNS(p, key, c.Servers, c.Enabled); err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err != nil {
		return err
	}
	if changed {
		if !n.prefsCommit(prefs) {
			return n.err("commit service DNS")
		}
		steps.Mark(ctx, "DNS commit")
		if !n.prefsApply(prefs) {
			return n.err("apply service DNS")
		}
		steps.Mark(ctx, "DNS apply")
	}
	return nil
}

func (n *native) watch(ctx context.Context, events chan<- struct{}) (func(), error) {
	type result struct {
		loop uintptr
		err  error
	}
	ready := make(chan result, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		name := n.str("Masir DNS network changes")
		defer n.release(name)
		store := n.storeCreate(0, name, notifyCallback, 0)
		if store == 0 {
			ready <- result{err: n.err("watch network state")}
			return
		}
		defer n.release(store)
		patterns := n.array([]string{
			"State:/Network/Global/.*", "State:/Network/Service/.*/(DNS|IPv4|IPv6)",
			"Setup:/Network/.*",
		})
		defer n.release(patterns)
		if !n.storeNotify(store, 0, patterns) {
			ready <- result{err: n.err("subscribe to network changes")}
			return
		}
		source := n.storeSource(0, store, 0)
		if source == 0 {
			ready <- result{err: n.err("create network event source")}
			return
		}
		defer n.release(source)
		mode := n.str("kCFRunLoopDefaultMode")
		defer n.release(mode)
		loop := n.loopCurrent()
		watchers.Store(store, events)
		defer watchers.Delete(store)
		n.loopAdd(loop, source, mode)
		defer n.loopRemove(loop, source, mode)
		ready <- result{loop: loop}
		for ctx.Err() == nil {
			// CFRunLoopStop affects only an active run. Bound the wait in case
			// cancellation lands between the context check and activation.
			n.loopRunMode(mode, 0.25, false)
		}
	}()
	r := <-ready
	if r.err != nil {
		<-done
		return nil, r.err
	}
	stopLoop := context.AfterFunc(ctx, func() { n.loopStop(r.loop) })
	return func() {
		stopLoop()
		n.loopStop(r.loop)
		<-done
	}, nil
}
