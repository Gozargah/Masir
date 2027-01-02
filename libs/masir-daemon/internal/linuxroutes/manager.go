package linuxroutes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/command"
	"github.com/Gozargah/Masir/libs/masir-core/leftover"
	"github.com/Gozargah/Masir/libs/masir-core/limits"
	"github.com/Gozargah/Masir/libs/masir-daemon/internal/systemdns"
)

// kernel is the part of the system's routing that the Manager changes.
type kernel interface {
	// rules lists the policy rules of one family, or errNoFamily.
	rules(v6 bool) ([]rule, error)
	addRule(rule) error
	delRule(rule) error
	// setDefault makes the tunnel the default route of Masir's table.
	setDefault(v6 bool, tun string) error
	clearTable(v6 bool) error
	// addresses are the machine's own, without those of the tunnel and loopback.
	addresses(tun string) ([]netip.Addr, error)
	// watch calls changed after somebody changes the firewall or the policy rules.
	watch(ctx context.Context, changed func())
}

// errNoFamily means that the kernel runs without IPv6 (ipv6.disable=1).
var errNoFamily = errors.New("address family not supported")

// Manager owns the routes and rules that bring traffic into the tunnel.
type Manager struct {
	kernel kernel
	run    func(ctx context.Context, stdin, name string, args ...string) ([]byte, error)
	hold   func(ctx context.Context, tables []string, rules string) (release func(), ended <-chan struct{}, err error)
	proc   string // /proc
	notes  string // where a note outlives this process, or empty

	mu       sync.Mutex
	tun      string // empty while the tunnel is down
	release  func() // ends the process that holds the table, if one does
	ended    <-chan struct{}
	marking  bool      // replies are marked; without nft, rules for the own addresses stand in
	tables   []string  // what marks them
	refused  time.Time // when nft last refused to add the table
	validate bool      // Masir turned on src_valid_mark, this process or one that was killed
	lastErr  string
	cancel   context.CancelFunc
	done     chan struct{}
}

func newManager(k kernel) *Manager {
	return &Manager{
		kernel: k,
		hold:   holdTables,
		proc:   "/proc",
		run: func(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
			cmd := exec.Command(name, args...)
			cmd.Stdin = strings.NewReader(stdin)
			// nft takes a change whole or not at all, so one that is ended left nothing half done.
			return command.CombinedOutput(ctx, limits.Action, cmd)
		},
	}
}

// The daemon is told at once when something it watches changes. This is for what it missed.
var watchInterval = 10 * time.Second

// settleTime keeps a program that changes the firewall many times in a row from making the
// daemon look as often.
const settleTime = 100 * time.Millisecond

// refusedWait is the time between attempts to add a table that nft refused. What a kernel
// lacks doesn't come back in seconds, as nft itself does when somebody installs it.
const refusedWait = time.Minute

// Recover removes what a daemon that crashed left behind.
func (m *Manager) Recover() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.remove()
}

// Start sends the machine's traffic into the tunnel called tun, which must be up.
func (m *Manager) Start(ctx context.Context, tun string) error {
	if tun == "" {
		return errors.New("TUN interface name is empty")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tun == tun {
		return m.sync(ctx)
	}
	if m.tun != "" {
		return errors.New("the routes already lead to another tunnel")
	}
	m.tun = tun
	// Packets have to be marked before the routes change: Xray answers a packet of a
	// connection it doesn't know with a reset, which would end the connection.
	if err := m.mark(ctx); err != nil {
		log.Printf("tunnel routes: %v; until that works, connections to services of this machine are kept by its addresses, and ones that it forwards, such as published container ports, are not", err)
	}
	if err := m.sync(ctx); err != nil {
		m.tun = ""
		return errors.Join(err, m.remove())
	}
	watching, cancel := context.WithCancel(context.Background())
	m.cancel, m.done = cancel, make(chan struct{})
	go m.watch(watching, m.done)
	return nil
}

// Stop gives the routes back. Connections from the network aren't affected.
func (m *Manager) Stop() error {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.cancel, m.done = nil, nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tun == "" {
		return nil
	}
	m.tun, m.lastErr = "", ""
	return m.remove()
}

func (m *Manager) watch(ctx context.Context, done chan struct{}) {
	defer close(done)
	changes := make(chan struct{}, 1)
	go m.kernel.watch(ctx, func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	})
	t := time.NewTicker(watchInterval)
	defer t.Stop()
	for {
		m.mu.Lock()
		ended := m.ended
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ended:
		case <-changes:
		case <-t.C:
		}
		m.mu.Lock()
		m.repair(ctx)
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-time.After(settleTime):
		}
	}
}

// repair puts back what something else removed: a reload of the system's firewall drops
// the table, and systemd-networkd drops rules that it doesn't know. The caller holds m.mu.
func (m *Manager) repair(ctx context.Context) {
	// Without its process the table is gone. Without marks there is none to lose.
	missing := !m.marking
	select {
	case <-m.ended:
		m.ended = nil // once is enough
		missing = true
	default:
	}
	// Only the names: nothing here depends on how nft prints a table. When nft can't tell,
	// the table is most likely fine, and adding it again would first remove it, which ends
	// connections from the network that send something just then.
	if there, err := m.presentTables(ctx); err == nil {
		missing = !m.marking || slices.ContainsFunc(m.tables, func(t string) bool { return !slices.Contains(there, t) })
	}
	if !m.marking && time.Since(m.refused) < refusedWait {
		missing = false
	}
	if missing && ctx.Err() == nil {
		was := m.marking
		if err := m.mark(ctx); err == nil {
			log.Print("tunnel routes: the firewall table was missing; added it")
		} else if was {
			log.Printf("tunnel routes: %v", err)
		}
	}
	err := m.sync(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil && err.Error() != m.lastErr {
		log.Printf("tunnel routes: %v", err)
	}
	m.lastErr = ""
	if err != nil {
		m.lastErr = err.Error()
	}
}

// mark installs the table that marks replies.
func (m *Manager) mark(ctx context.Context) error {
	m.marking = false
	var foreign []rule
	for _, v6 := range []bool{false, true} {
		if have, err := m.kernel.rules(v6); err == nil {
			foreign = append(foreign, foreignMarks(have)...)
		}
	}
	strict := m.strictFilter()
	rules := markRules(m.tun, m.existingPorts(), foreignMarks(foreign), strict)
	var release func()
	var ended <-chan struct{}
	err := m.dropTables(ctx)
	if err == nil {
		release, ended, err = m.addTables(ctx, rules)
	}
	m.noteProblem(err)
	m.refused = time.Time{}
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, exec.ErrNotFound) {
			m.refused = time.Now()
		}
		return fmt.Errorf("can't mark replies to connections from the network: %w", err)
	}
	m.release, m.ended = release, ended
	m.marking = true
	if strict {
		// Without this the kernel ignores the mark when it checks where a packet came from.
		m.validateMark()
	}
	return nil
}

// addTables adds the table in the first form that the kernel takes, and keeps others from
// removing it where it can.
func (m *Manager) addTables(ctx context.Context, rules string) (release func(), ended <-chan struct{}, err error) {
	_, noIPv6 := m.kernel.rules(true)
	for i, tables := range markForms(!errors.Is(noIPv6, errNoFamily)) {
		release, ended, holdErr := m.hold(ctx, tables, tablesWith(tables, "\tflags owner\n"+rules))
		if holdErr != nil {
			var out []byte
			if out, err = m.run(ctx, tablesWith(tables, rules), "nft", "-f", "-"); err != nil {
				err = fmt.Errorf("%w: %s", err, systemdns.NftProblem(out))
				if ctx.Err() != nil || errors.Is(err, exec.ErrNotFound) {
					return nil, nil, err
				}
				continue
			}
			// Linux before 5.12, for example.
			log.Printf("tunnel routes: a reload of the firewall can end connections from the network: %v", holdErr)
		}
		if i > 0 {
			log.Printf("tunnel routes: this kernel has no inet firewall tables; using %s", strings.Join(tables, " and "))
		}
		m.tables = tables
		return release, ended, nil
	}
	return nil, nil, err
}

// noteProblem leaves nft's error for doctor, or takes it back. Without nft there is none:
// doctor then says to install it.
func (m *Manager) noteProblem(err error) {
	if m.notes == "" {
		return
	}
	file := filepath.Join(m.notes, leftover.ReplyMarkNote)
	if err == nil || errors.Is(err, exec.ErrNotFound) {
		_ = os.Remove(file)
		return
	}
	err = os.WriteFile(file, []byte(strings.TrimPrefix(err.Error(), "exit status 1: ")+"\n"), 0o644)
	if err == nil {
		err = os.Chmod(file, 0o644) // whatever the umask: doctor runs as an ordinary account
	}
	if err != nil {
		log.Printf("tunnel routes: %v", err)
	}
}

// sync makes the system's rules and routes what they should be. It changes nothing when
// they are, so that it can run after each change that it is told about.
func (m *Manager) sync(ctx context.Context) error {
	var addresses []netip.Addr
	if !m.marking {
		var err error
		if addresses, err = m.kernel.addresses(m.tun); err != nil {
			return fmt.Errorf("read this machine's addresses: %w", err)
		}
	}
	for _, v6 := range []bool{false, true} {
		have, err := m.kernel.rules(v6)
		if v6 && errors.Is(err, errNoFamily) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read the routing rules: %w", err)
		}
		var want []rule
		carry := !v6
		if v6 {
			if carry, err = m.carryIPv6(); err != nil {
				return fmt.Errorf("turn on IPv6 for the tunnel: %w", err)
			}
		}
		if carry {
			if err := m.kernel.setDefault(v6, m.tun); err != nil {
				return fmt.Errorf("route traffic to the tunnel: %w", err)
			}
			want = wantedRules(v6, have, addresses)
		}
		for _, r := range want {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !slices.Contains(have, r) {
				if err := m.kernel.addRule(r); err != nil {
					return fmt.Errorf("add routing rule %q: %w", r, err)
				}
			}
		}
		for _, r := range have {
			if ours(r) && !slices.Contains(want, r) {
				if err := m.kernel.delRule(r); err != nil {
					return fmt.Errorf("remove routing rule %q: %w", r, err)
				}
			}
		}
	}
	return nil
}

// carryIPv6 reports whether the tunnel has to take IPv6 traffic in, and makes sure that it
// can. Where IPv6 is off there is none, and the system refuses a route for it.
func (m *Manager) carryIPv6() (bool, error) {
	setting := filepath.Join(m.proc, "sys/net/ipv6/conf", m.tun, "disable_ipv6")
	data, err := os.ReadFile(setting)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(string(data)) == "0" {
		return true, nil
	}
	// It is off for new interfaces, but another one can still have it, and what leaves there
	// would go around the tunnel.
	addresses, err := m.kernel.addresses(m.tun)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(addresses, netip.Addr.Is6) {
		return false, nil
	}
	return true, os.WriteFile(setting, []byte("0"), 0o644)
}

// remove takes away everything, first what leads to the tunnel and last the marks, so that
// no reply goes into it on the way.
func (m *Manager) remove() error {
	var errs []error
	for _, v6 := range []bool{false, true} {
		have, err := m.kernel.rules(v6)
		if v6 && errors.Is(err, errNoFamily) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("read the routing rules: %w", err))
			continue
		}
		for _, r := range slices.Backward(have) {
			if !ours(r) {
				continue
			}
			if err := m.kernel.delRule(r); err != nil {
				errs = append(errs, fmt.Errorf("remove routing rule %q: %w", r, err))
			}
		}
		if err := m.kernel.clearTable(v6); err != nil {
			errs = append(errs, fmt.Errorf("remove the tunnel's routes: %w", err))
		}
	}
	m.marking = false
	m.refused = time.Time{}
	m.noteProblem(nil)
	if err := m.dropTables(context.Background()); err != nil && !errors.Is(err, exec.ErrNotFound) {
		errs = append(errs, err)
	}
	if m.validate || m.validMarkNoted() {
		m.validate = false
		if err := os.WriteFile(m.validMarkFile(), []byte("0"), 0o644); err != nil {
			errs = append(errs, err)
		} else if m.notes != "" {
			_ = os.Remove(m.validMarkNote())
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) validMarkNote() string { return filepath.Join(m.notes, leftover.ValidMarkNote) }

func (m *Manager) validMarkNoted() bool {
	if m.notes == "" {
		return false
	}
	_, err := os.Stat(m.validMarkNote())
	return err == nil
}

// listed reports whether a table is in what "nft list tables" says.
func listed(out []byte, table string) bool {
	return bytes.Contains(out, []byte("table "+table+"\n"))
}

// presentTables lists Masir's tables in the firewall, whichever form added them.
func (m *Manager) presentTables(ctx context.Context) ([]string, error) {
	out, err := m.run(ctx, "", "nft", "list", "tables")
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, systemdns.NftProblem(out))
	}
	var present []string
	for _, family := range []string{"inet", "ip", "ip6"} {
		if t := family + " " + markTable; listed(out, t) {
			present = append(present, t)
		}
	}
	return present, nil
}

func (m *Manager) dropTables(ctx context.Context) error {
	if m.release != nil {
		m.release()
		m.release, m.ended = nil, nil
	}
	tables, err := m.presentTables(ctx)
	if errors.Is(err, exec.ErrNotFound) {
		return fmt.Errorf("remove the firewall table: %w", err)
	}
	if err != nil {
		// nft can't tell which there are, so go by what this process added, or most add.
		if tables = m.tables; len(tables) == 0 {
			tables = markForms(false)[0]
		}
	}
	if len(tables) > 0 {
		// Adding one first makes the removal succeed when it isn't there.
		var remove strings.Builder
		for _, t := range tables {
			fmt.Fprintf(&remove, "add table %[1]s\ndelete table %[1]s\n", t)
		}
		if out, err := m.run(ctx, remove.String(), "nft", "-f", "-"); err != nil {
			return fmt.Errorf("remove the firewall table: %w: %s", err, systemdns.NftProblem(out))
		}
	}
	m.tables = nil
	return nil
}

func (m *Manager) existingPorts() ports {
	read := func(names ...string) []string {
		var tables []string
		for _, name := range names {
			data, _ := os.ReadFile(filepath.Join(m.proc, "net", name)) // there may be no IPv6
			tables = append(tables, string(data))
		}
		return tables
	}
	ephemeral := [2]uint16{32768, 60999}
	if data, err := os.ReadFile(filepath.Join(m.proc, "sys/net/ipv4/ip_local_port_range")); err == nil {
		_, _ = fmt.Sscan(string(data), &ephemeral[0], &ephemeral[1])
	}
	return localPorts(read("tcp", "tcp6"), read("udp", "udp6"), ephemeral)
}

// strictFilter reports whether the kernel drops packets that come in on another interface
// than the way back uses. "default" counts too: interfaces that appear later get it.
func (m *Manager) strictFilter() bool {
	files, _ := filepath.Glob(filepath.Join(m.proc, "sys/net/ipv4/conf/*/rp_filter"))
	strict := false
	for _, f := range files {
		data, _ := os.ReadFile(f)
		switch value := strings.TrimSpace(string(data)); {
		case value == "2" && filepath.Base(filepath.Dir(f)) == "all":
			return false // the larger of the two applies
		case value == "1":
			strict = true
		}
	}
	return strict
}

func (m *Manager) validMarkFile() string {
	return filepath.Join(m.proc, "sys/net/ipv4/conf/all/src_valid_mark")
}

func (m *Manager) validateMark() {
	data, err := os.ReadFile(m.validMarkFile())
	if err == nil && strings.TrimSpace(string(data)) == "0" {
		if m.notes != "" {
			_ = os.WriteFile(m.validMarkNote(), nil, 0o644)
		}
		if err = os.WriteFile(m.validMarkFile(), []byte("1"), 0o644); err == nil {
			m.validate = true
		}
	}
	if err != nil {
		log.Printf("tunnel routes: the strict reverse path filter may drop connections from the network: %v", err)
	}
}
