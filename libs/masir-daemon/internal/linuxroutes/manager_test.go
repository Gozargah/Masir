package linuxroutes

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Gozargah/Masir/libs/masir-core/leftover"
	"github.com/Gozargah/Masir/libs/masir-core/tunroute"
)

// fakeSystem is a kernel and its nft command. log is what was done, in order.
type fakeSystem struct {
	mu       sync.Mutex
	have     map[bool][]rule
	defaults map[bool]string
	table    string   // what nft holds of Masir's
	left     []string // Masir's tables in other families, from an earlier daemon
	tries    []string // the first line of what nft was asked to add
	noNft    bool
	lacks    []string // what the kernel doesn't support, as it is in the rules
	failList bool     // nft can't list the tables just now
	holder   chan struct{}
	owned    bool // the kernel knows tables that belong to a process
	noIPv6   bool
	only4    bool // no interface has an IPv6 address
	failAdd  int  // the priority that can't be added
	log      []string
	changed  func()
	watching chan struct{}
}

func (f *fakeSystem) rules(v6 bool) ([]rule, error) {
	if v6 && f.noIPv6 {
		return nil, errNoFamily
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.have[v6]), nil
}

func (f *fakeSystem) addRule(r rule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.priority == f.failAdd {
		return errors.New("refused")
	}
	f.log = append(f.log, "add "+r.String())
	f.have[r.v6] = append(f.have[r.v6], r)
	return nil
}

func (f *fakeSystem) delRule(r rule) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "del "+r.String())
	f.have[r.v6] = slices.DeleteFunc(f.have[r.v6], func(h rule) bool { return h == r })
	return nil
}

func (f *fakeSystem) setDefault(v6 bool, tun string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.defaults[v6] != tun {
		f.log = append(f.log, "route "+tun)
	}
	f.defaults[v6] = tun
	return nil
}

func (f *fakeSystem) clearTable(v6 bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.defaults, v6)
	return nil
}

func (f *fakeSystem) addresses(string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	addresses := []netip.Addr{netip.MustParseAddr("10.200.0.1")}
	if !f.only4 {
		addresses = append(addresses, netip.MustParseAddr("2001:db8::1"))
	}
	return addresses, nil
}

func (f *fakeSystem) watch(ctx context.Context, changed func()) {
	f.mu.Lock()
	f.changed = changed
	f.mu.Unlock()
	close(f.watching)
}

func (f *fakeSystem) nft(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.noNft:
		return nil, &exec.Error{Name: name, Err: exec.ErrNotFound}
	case args[0] == "list" && f.failList:
		return []byte("netlink: Error: cache initialization failed"), errors.New("exit status 1")
	case args[0] == "list":
		out := "table inet masir_dns\ntable bridge masir_tun\n"
		for line := range strings.Lines(f.table) {
			if strings.HasPrefix(line, "table ") {
				out += strings.Replace(line, " {", "", 1)
			}
		}
		for _, t := range f.left {
			out += "table " + t + "\n"
		}
		return []byte(out), nil
	}
	adds := strings.HasPrefix(stdin, "table ")
	if adds {
		f.tries = append(f.tries, tableNames(stdin))
	}
	for _, lack := range f.lacks {
		if strings.Contains(stdin, lack) {
			return []byte("/dev/stdin:3:1-9: Error: Could not process rule: Operation not supported\n\t" + lack + "\n\t^^^\n" +
				strings.Repeat("/dev/stdin:9:1-9: Error: Could not process rule: No such file or directory\n", 9)), errors.New("exit status 1")
		}
	}
	switch {
	case adds:
		f.log = append(f.log, "nft on")
		f.table = stdin
	case stdin != "":
		f.log = append(f.log, "nft off")
		f.table = ""
		f.left = slices.DeleteFunc(f.left, func(t string) bool { return strings.Contains(stdin, "\ndelete table "+t+"\n") })
	}
	return nil, nil
}

// tableNames are the tables that rules adds.
func tableNames(rules string) string {
	var names []string
	for line := range strings.Lines(rules) {
		if name, ok := strings.CutPrefix(line, "table "); ok {
			names = append(names, strings.TrimSuffix(name, " {\n"))
		}
	}
	return strings.Join(names, "+")
}

func (f *fakeSystem) hold(_ context.Context, tables []string, rules string) (func(), <-chan struct{}, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.owned || strings.Count(rules, " {\n\tflags owner\n") != len(tables) || tableNames(rules) != strings.Join(tables, "+") ||
		slices.ContainsFunc(f.lacks, func(lack string) bool { return strings.Contains(rules, lack) }) {
		return nil, nil, errors.New("not supported")
	}
	f.log = append(f.log, "nft held")
	f.table = rules
	f.holder = make(chan struct{})
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.log = append(f.log, "nft released")
		f.table = ""
	}, f.holder, nil
}

func (f *fakeSystem) steps() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.log, "\n")
}

var ordinary = []rule{{priority: 0, table: 255}, {priority: 32766, table: mainTable}, {priority: 32767, table: 253}}

func newFake(t *testing.T) (*Manager, *fakeSystem) {
	t.Helper()
	f := &fakeSystem{have: map[bool][]rule{false: slices.Clone(ordinary)}, defaults: map[bool]string{}, watching: make(chan struct{})}
	for _, r := range ordinary {
		r.v6 = true
		f.have[true] = append(f.have[true], r)
	}
	m := newManager(f)
	m.run, m.hold, m.proc = f.nft, f.hold, t.TempDir()
	setIPv6(t, m, "0")
	return m, f
}

// setIPv6 writes the tunnel's disable_ipv6 setting and returns its file.
func setIPv6(t *testing.T, m *Manager, disabled string) string {
	t.Helper()
	file := filepath.Join(m.proc, "sys/net/ipv6/conf/utun10/disable_ipv6")
	if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(disabled+"\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	return file
}

func start(t *testing.T, m *Manager) {
	t.Helper()
	if err := m.Start(context.Background(), "utun10"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Stop() })
}

func TestStartMarksRepliesBeforeItMovesTheRoutes(t *testing.T) {
	m, f := newFake(t)
	start(t, m)
	want := `nft on
route utun10
add 32763: fwmark 0x353/0xffffffff lookup 254
add 32764: not fwmark 0x2000/0x2000 lookup 254 suppress_prefixlength 0
add 32765: not fwmark 0x2000/0x2000 lookup 7353
route utun10
add 32763: fwmark 0x353/0xffffffff lookup 254
add 32764: not fwmark 0x2000/0x2000 lookup 254 suppress_prefixlength 0
add 32765: not fwmark 0x2000/0x2000 lookup 7353`
	if got := f.steps(); got != want {
		t.Fatalf("steps:\n%s\nwant:\n%s", got, want)
	}
	if err := m.Start(context.Background(), "utun10"); err != nil || f.steps() != want {
		t.Fatalf("a second start changed something: %v\n%s", err, f.steps())
	}
	if err := m.Start(context.Background(), "utun11"); err == nil {
		t.Fatal("started for a second tunnel")
	}
}

func TestStopRemovesEverythingAndTheMarksLast(t *testing.T) {
	m, f := newFake(t)
	start(t, m)
	f.log = nil
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.have[false], ordinary) || len(f.have[true]) != len(ordinary) || len(f.defaults) != 0 || f.table != "" {
		t.Fatalf("left behind: %v %v %q", f.have, f.defaults, f.table)
	}
	if steps := strings.Split(f.steps(), "\n"); !strings.Contains(steps[0], "lookup 7353") || steps[len(steps)-1] != "nft off" {
		t.Fatalf("order: %v", steps)
	}
}

func TestAHeldTableStaysUntilTheRoutesAreGone(t *testing.T) {
	m, f := newFake(t)
	f.owned = true
	start(t, m)
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	steps := strings.Split(f.steps(), "\n")
	if steps[0] != "nft held" || steps[len(steps)-1] != "nft released" || slices.Contains(steps, "nft on") {
		t.Fatalf("steps: %q", steps)
	}
}

// The kernel doesn't say that a table went away with its process.
func TestTheTableComesBackWhenItsProcessDies(t *testing.T) {
	m, f := newFake(t)
	f.owned = true
	start(t, m)
	<-f.watching
	f.mu.Lock()
	f.table = ""
	close(f.holder)
	f.mu.Unlock()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		f.mu.Lock()
		back := f.table != ""
		f.mu.Unlock()
		if back {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("not repaired")
		}
	}
}

// Adding the table again starts with removing it. When nft can't say whether it is there,
// that would only end connections.
func TestAFailedListLeavesTheTableAlone(t *testing.T) {
	m, f := newFake(t)
	f.owned = true
	start(t, m)
	repair := func() string {
		m.mu.Lock()
		defer m.mu.Unlock()
		f.mu.Lock()
		f.log = nil
		f.mu.Unlock()
		m.repair(context.Background())
		return f.steps()
	}
	f.mu.Lock()
	f.failList = true
	f.mu.Unlock()
	if steps := repair(); steps != "" {
		t.Fatalf("repaired what isn't missing:\n%s", steps)
	}

	// The process that has the table is known to be gone, whatever nft says.
	f.mu.Lock()
	f.table = ""
	close(f.holder)
	f.mu.Unlock()
	repair() // unless the watcher did it first
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.table == "" {
		t.Fatal("the table didn't come back")
	}
}

func TestRecoverRemovesOnlyMasirsLeftovers(t *testing.T) {
	m, f := newFake(t)
	others := []rule{
		{priority: 32762, from: netip.MustParsePrefix("10.0.0.0/24"), table: mainTable},
		{priority: 32763, mark: 1, mask: 0xffffffff, table: 100},
		{priority: 32764, table: mainTable, noDefault: true},
		{priority: 5210, mark: tailscaleMark, mask: tailscaleMask, table: mainTable},
	}
	f.have[false] = append(f.have[false], others...)
	f.have[false] = append(f.have[false], wantedRules(false, others, []netip.Addr{netip.MustParseAddr("192.0.2.7")})...)
	if err := m.Recover(); err != nil {
		t.Fatal(err)
	}
	if want := append(slices.Clone(ordinary), others...); !slices.Equal(f.have[false], want) {
		t.Fatalf("rules = %v, want %v", f.have[false], want)
	}
}

func TestAFailedStartLeavesNothing(t *testing.T) {
	m, f := newFake(t)
	f.failAdd = tunroute.PriorityTunnel
	if err := m.Start(context.Background(), "utun10"); err == nil {
		t.Fatal("the failure is hidden")
	}
	if !slices.Equal(f.have[false], ordinary) || f.table != "" {
		t.Fatalf("left behind: %v %q", f.have[false], f.table)
	}
	f.failAdd = 0
	start(t, m)
}

func TestWithoutNftTheOwnAddressesKeepTheirConnections(t *testing.T) {
	m, f := newFake(t)
	f.noNft = true
	start(t, m)
	v4 := rule{priority: tunroute.PriorityAddress, from: netip.MustParsePrefix("10.200.0.1/32"), table: mainTable}
	v6 := rule{v6: true, priority: tunroute.PriorityAddress, from: netip.MustParsePrefix("2001:db8::1/128"), table: mainTable}
	if !slices.Contains(f.have[false], v4) || !slices.Contains(f.have[true], v6) || slices.Contains(f.have[false], v6) {
		t.Fatalf("rules = %v", f.have)
	}
	// Once nft works, marking replaces them: they let programs that choose an address past
	// the tunnel.
	f.noNft = false
	m.mu.Lock()
	m.repair(context.Background())
	m.mu.Unlock()
	if slices.Contains(f.have[false], v4) || slices.Contains(f.have[true], v6) || f.table == "" {
		t.Fatalf("rules = %v, table = %q", f.have, f.table)
	}
}

func TestTheMarksTakeTheBestFormThatTheKernelHas(t *testing.T) {
	const inet, ip, split = "inet masir_tun", "ip masir_tun", "ip masir_tun+ip6 masir_tun"
	for name, tc := range map[string]struct {
		lacks  []string
		noIPv6 bool
		tries  []string
		marks  string
	}{
		"everything":             {nil, false, []string{inet}, inet},
		"no inet":                {[]string{"table inet"}, false, []string{inet, split}, split},
		"no inet and no IPv6":    {[]string{"table inet", "table ip6"}, true, []string{inet, ip}, ip},
		"IPv6 can't be marked":   {[]string{"table inet", "table ip6"}, false, []string{inet, split}, ""},
		"unkernel":               {[]string{"table inet", "ct direction"}, true, []string{inet, ip}, ""},
		"an incomplete nftables": {[]string{"ct mark"}, false, []string{inet, split}, ""},
	} {
		for _, owned := range []bool{false, true} {
			m, f := newFake(t)
			m.notes = t.TempDir()
			f.owned, f.lacks, f.noIPv6 = owned, tc.lacks, tc.noIPv6
			start(t, m)
			tries := tc.tries
			if owned && tc.marks != "" {
				tries = tries[:len(tries)-1] // the process that keeps the table added the last one
			}
			if !slices.Equal(f.tries, tries) || tableNames(f.table) != tc.marks || m.marking != (tc.marks != "") {
				t.Errorf("%s: tried %q, added %q", name, f.tries, tableNames(f.table))
			}
			// Services stay reachable by the machine's addresses, and doctor can say why.
			byAddress := slices.ContainsFunc(f.have[false], func(r rule) bool { return r.priority == tunroute.PriorityAddress })
			note, _ := os.ReadFile(filepath.Join(m.notes, leftover.ReplyMarkNote))
			if byAddress != (tc.marks == "") || (len(note) > 0) != (tc.marks == "") {
				t.Errorf("%s: by address %v, note %q", name, byAddress, note)
			}
			if tc.marks == "" && string(note) != "Could not process rule: Operation not supported ("+tc.lacks[len(tc.lacks)-1]+")\n" {
				t.Errorf("%s: note %q", name, note)
			}
			// What the kernel lacks isn't tried again at each look.
			f.tries = nil
			m.mu.Lock()
			m.repair(context.Background())
			m.mu.Unlock()
			if len(f.tries) > 0 {
				t.Errorf("%s: tried again at once: %q", name, f.tries)
			}
			if err := m.Stop(); err != nil || f.table != "" || !slices.Equal(f.have[false], ordinary) {
				t.Errorf("%s: Stop = %v, left %q %v", name, err, f.table, f.have[false])
			}
			if _, err := os.Stat(filepath.Join(m.notes, leftover.ReplyMarkNote)); err == nil {
				t.Errorf("%s: the note is still there", name)
			}
		}
	}
}

// A kernel without nftables refuses to list and to remove as well.
func TestAnNftThatRefusesEverythingIsAskedOnceAMinute(t *testing.T) {
	m, f := newFake(t)
	m.notes = t.TempDir()
	f.failList, f.lacks = true, []string{"table "}
	start(t, m)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.marking || time.Since(m.refused) > refusedWait {
		t.Fatalf("marking %v, refused %v", m.marking, m.refused)
	}
	last := m.refused
	m.repair(context.Background())
	if m.refused != last {
		t.Error("tried again at once")
	}
	m.refused = time.Now().Add(-refusedWait)
	m.repair(context.Background())
	if time.Since(m.refused) > refusedWait/2 {
		t.Error("not tried again after the wait")
	}
	if _, err := os.Stat(filepath.Join(m.notes, leftover.ReplyMarkNote)); err != nil {
		t.Error("doctor can't tell why:", err)
	}
}

func TestEveryFormOfTheTableIsKeptAndRemoved(t *testing.T) {
	m, f := newFake(t)
	f.lacks = []string{"table inet"}
	start(t, m)
	f.mu.Lock()
	f.table, _, _ = strings.Cut(f.table, "table ip6") // somebody removed one of the two
	f.mu.Unlock()
	m.mu.Lock()
	m.repair(context.Background())
	m.mu.Unlock()
	if got := tableNames(f.table); got != "ip masir_tun+ip6 masir_tun" {
		t.Fatalf("repaired to %q", got)
	}
	for _, left := range [][]string{{"inet masir_tun"}, {"ip masir_tun"}, {"ip masir_tun", "ip6 masir_tun"}} {
		m, f := newFake(t)
		f.left = slices.Clone(left)
		if err := m.Recover(); err != nil || len(f.left) > 0 {
			t.Errorf("%q: Recover = %v, left %q", left, err, f.left)
		}
	}
	// Not knowing isn't the same as none.
	f.failList = true
	if err := m.Recover(); err != nil {
		t.Errorf("Recover = %v, though it removed what it added", err)
	}
	if err := m.Recover(); err == nil {
		t.Error("hid that a table may still be there")
	}
}

func TestWithoutIPv6(t *testing.T) {
	m, f := newFake(t)
	f.noIPv6 = true
	start(t, m)
	if f.defaults[true] != "" || f.defaults[false] != "utun10" {
		t.Fatalf("routes = %v", f.defaults)
	}
}

func TestWhatOthersRemoveComesBack(t *testing.T) {
	m, f := newFake(t)
	start(t, m)
	<-f.watching
	f.mu.Lock()
	f.table = ""
	f.have[false] = slices.Clone(ordinary)
	f.mu.Unlock()
	f.changed()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		f.mu.Lock()
		back := f.table != "" && len(f.have[false]) == len(ordinary)+3
		f.mu.Unlock()
		if back {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("not repaired")
		}
	}
}

// Tailscale's packets go to the main table before Masir's rules at the end are reached.
func TestTailscalesPacketsGoIntoTheTunnel(t *testing.T) {
	m, f := newFake(t)
	start(t, m)
	f.have[false] = append(f.have[false], rule{priority: 5230, mark: tailscaleMark, mask: tailscaleMask, table: 253},
		rule{priority: 5210, mark: tailscaleMark, mask: tailscaleMask, table: mainTable})
	sync := func() {
		if err := m.sync(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	sync()
	local := rule{priority: 5208, mark: tailscaleMark, mask: 0xff2000, table: mainTable, noDefault: true}
	tunnel := rule{priority: 5209, mark: tailscaleMark, mask: 0xff2000, table: tunroute.Table}
	if !slices.Contains(f.have[false], local) || !slices.Contains(f.have[false], tunnel) {
		t.Fatalf("rules = %v", f.have[false])
	}
	f.have[false] = slices.DeleteFunc(f.have[false], func(r rule) bool { return r.mask == tailscaleMask })
	sync()
	if slices.Contains(f.have[false], local) || slices.Contains(f.have[false], tunnel) {
		t.Fatalf("still there without Tailscale: %v", f.have[false])
	}
}

func TestMarkRules(t *testing.T) {
	got := markRules("utun10", ports{tcpServers: []uint16{22, 443}, tcpClients: []uint16{40000}, udpServers: []uint16{51820}, udpClients: []uint16{50000}},
		[]rule{{mark: 0x1, mask: 0xffffffff}}, true)
	want := `	chain prerouting {
		type filter hook prerouting priority -140; policy accept;
		iifname "utun10" ct direction original ct mark set ct mark or 0x1000
		iifname { "lo", "utun10" } accept
		fib daddr type local meta mark set meta mark or 0x2000
		meta mark and 0xffffffff == 0x1 accept
		fib daddr type local tcp dport { 40000 } tcp flags & syn == 0 ct state new ct mark set ct mark or 0x1000
		fib daddr type local udp dport { 50000 } ct state new ct mark set ct mark or 0x1000
		udp dport { 51820 } ct direction reply ct mark set ct mark or 0x2000
		ct direction reply ct mark and 0x1000 == 0 meta mark set meta mark or 0x2000
	}
	chain output {
		type route hook output priority -140; policy accept;
		oifname "lo" accept
		meta mark 0x353 accept
		meta mark and 0xffffffff == 0x1 accept
		tcp sport { 22, 443 } tcp flags & syn == 0 ct state { new, invalid } meta mark set meta mark or 0x2000 ct mark set ct mark or 0x2000
		ct mark and 0x2000 != 0 meta mark set meta mark or 0x2000 accept
		ct direction reply ct mark and 0x1000 == 0 meta mark set meta mark or 0x2000
	}
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if plain := markRules("utun10", ports{}, nil, false); strings.Contains(plain, "{ }") || strings.Contains(plain, "fib") {
		t.Fatalf("rules for nothing:\n%s", plain)
	}
}

func TestCommandLine(t *testing.T) {
	if got, want := commandLine("table inet t {\n\tflags owner\n}\n"), "table inet t {; flags owner;}\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if line := commandLine(markRules("utun10", ports{}, nil, true)); strings.Count(line, "\n") != 1 || strings.Contains(line, "\t") {
		t.Fatalf("not one line without tabs: %q", line)
	}
}

func TestForeignMarks(t *testing.T) {
	exact := rule{priority: 100, mark: 1, mask: 0xffffffff, table: 100}
	wgQuick := rule{priority: 32761, mark: 0xca6c, mask: 0xffffffff, not: true, table: 51820}
	have := append(wantedRules(false, nil, nil), exact, exact,
		rule{priority: 5210, mark: tailscaleMark, mask: tailscaleMask, table: mainTable},
		wgQuick)
	got := foreignMarks(have)
	if !slices.Equal(got, []rule{exact, wgQuick}) {
		t.Fatalf("foreign = %v", got)
	}
	// WireGuard's own packets keep their mark: with another bit they would go into wg0.
	if n := strings.Count(markRules("utun10", ports{}, got, false), "meta mark and 0xffffffff == 0xca6c accept\n"); n != 2 {
		t.Fatalf("WireGuard's mark is left alone in %d chains, want 2", n)
	}
}

func TestLocalPorts(t *testing.T) {
	const header = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	tcp := header +
		"   0: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 1\n" + // sshd
		"   1: 0100C80A:0016 327100CB:9C40 01 00000000:00000000 00:00000000 00000000     0        0 2\n" + // a session
		"   2: 0100C80A:A001 0A0200C0:01BB 01 00000000:00000000 00:00000000 00000000     0        0 3\n" // opened here
	udp := header +
		"   0: 00000000:CA6C 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 4\n" + // 51820
		"   1: 00000000:0035 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 5\n" +
		"   2: 00000000:EA61 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 6\n" + // mosh, 60001
		"   3: 0100C80A:B001 0A0200C0:01BB 01 00000000:00000000 00:00000000 00000000     0        0 7\n"
	got := localPorts([]string{tcp, ""}, []string{udp}, [2]uint16{32768, 60999})
	if !slices.Equal(got.tcpServers, []uint16{22}) || !slices.Equal(got.tcpClients, []uint16{0xA001}) ||
		!slices.Equal(got.udpServers, []uint16{53, 60001}) || !slices.Equal(got.udpClients, []uint16{0xB001}) {
		t.Fatalf("ports = %+v", got)
	}
}

func TestStrictReversePathFilter(t *testing.T) {
	m, f := newFake(t)
	conf := func(iface, file, value string) string {
		p := filepath.Join(m.proc, "sys/net/ipv4/conf", iface, file)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(value+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	conf("all", "rp_filter", "2")
	conf("eth0", "rp_filter", "1")
	valid := conf("all", "src_valid_mark", "0")
	if m.strictFilter() {
		t.Fatal("a loose filter for all interfaces wins over a strict one for one")
	}
	conf("all", "rp_filter", "0")
	start(t, m)
	if data, _ := os.ReadFile(valid); string(data) != "1" || !strings.Contains(f.table, "fib daddr type local meta mark") {
		t.Fatalf("src_valid_mark = %q, table:\n%s", data, f.table)
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(valid); string(data) != "0" {
		t.Fatalf("src_valid_mark = %q after the stop", data)
	}
}

// Many servers turn IPv6 off with disable_ipv6. The kernel still has routing rules for it
// then, but refuses a route.
func TestIPv6TurnedOff(t *testing.T) {
	m, f := newFake(t)
	setIPv6(t, m, "1")
	f.only4 = true
	start(t, m)
	if f.defaults[false] != "utun10" || f.defaults[true] != "" || len(f.have[true]) != len(ordinary) {
		t.Fatalf("routes %v, IPv6 rules %v", f.defaults, f.have[true])
	}
	f.log = nil
	m.mu.Lock()
	m.repair(context.Background())
	m.mu.Unlock()
	if f.steps() != "" || m.lastErr != "" {
		t.Fatalf("repaired what isn't missing: %q %s", f.steps(), m.lastErr)
	}

	// Somebody turns it on, and off again, while the tunnel runs.
	for _, tc := range []struct {
		disabled string
		rules    int
	}{{"0", 3}, {"1", 0}} {
		setIPv6(t, m, tc.disabled)
		if err := m.Start(context.Background(), "utun10"); err != nil {
			t.Fatal(err)
		}
		if n := len(f.have[true]) - len(ordinary); n != tc.rules {
			t.Errorf("disable_ipv6=%s: %d rules, want %d", tc.disabled, n, tc.rules)
		}
	}
	if err := m.Stop(); err != nil {
		t.Fatal(err)
	}
}

// Off for new interfaces only: what the machine's other interface sends would go around
// the tunnel.
func TestIPv6TurnedOffForTheTunnelOnly(t *testing.T) {
	m, f := newFake(t)
	file := setIPv6(t, m, "1")
	start(t, m)
	if data, _ := os.ReadFile(file); string(data) != "0" {
		t.Errorf("disable_ipv6 = %q", data)
	}
	if f.defaults[true] != "utun10" || len(f.have[true]) != len(ordinary)+3 {
		t.Errorf("routes %v, IPv6 rules %v", f.defaults, f.have[true])
	}
}

// A daemon that is killed can't turn src_valid_mark off again. The next one that cleans up
// does, and leaves alone what somebody else turned on.
func TestAKilledDaemonsValidMarkIsTurnedOffLater(t *testing.T) {
	for _, before := range []string{"0", "1"} {
		m, _ := newFake(t)
		m.notes = t.TempDir()
		conf := filepath.Join(m.proc, "sys/net/ipv4/conf/all")
		if err := os.MkdirAll(conf, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{"rp_filter": "1", "src_valid_mark": before} {
			if err := os.WriteFile(filepath.Join(conf, name), []byte(value), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		start(t, m)
		next, _ := newFake(t)
		next.proc, next.notes = m.proc, m.notes
		for range 2 {
			if err := next.Recover(); err != nil {
				t.Fatal(err)
			}
			if data, _ := os.ReadFile(m.validMarkFile()); string(data) != before {
				t.Errorf("src_valid_mark was %s and is %s", before, data)
			}
		}
		if next.validMarkNoted() {
			t.Error("the note is still there")
		}
	}
}
