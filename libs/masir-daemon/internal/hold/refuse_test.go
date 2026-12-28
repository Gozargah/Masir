//go:build darwin || linux || windows

package hold

import (
	"bytes"
	"encoding/binary"
	"io"
	"net/netip"
	"testing"
	"time"

	"github.com/xtls/xray-core/proxy/tun"
)

// connect is a packet that opens a connection, or another one with those flags.
func connect(from, to string, flags byte) []byte {
	a, b := netip.MustParseAddrPort(from), netip.MustParseAddrPort(to)
	var p []byte
	if a.Addr().Is4() {
		p = make([]byte, 20, 64)
		p[0], p[9] = 0x45, 6
		copy(p[12:], a.Addr().AsSlice())
		copy(p[16:], b.Addr().AsSlice())
	} else {
		p = make([]byte, 40, 64)
		p[0], p[6] = 0x60, 6
		copy(p[8:], a.Addr().AsSlice())
		copy(p[24:], b.Addr().AsSlice())
	}
	t := make([]byte, 24) // with an option
	binary.BigEndian.PutUint16(t, a.Port())
	binary.BigEndian.PutUint16(t[2:], b.Port())
	binary.BigEndian.PutUint32(t[4:], 0xffffffff)
	t[12], t[13] = 6<<4, flags
	return append(p, t...)
}

func TestRefusal(t *testing.T) {
	for _, tc := range []struct {
		from, to   string
		head, addr int
	}{
		{"192.0.2.1:50000", "1.1.1.1:443", 20, 12},
		{"[2001:db8::1]:50000", "[2606:4700::1111]:443", 40, 8},
	} {
		_, out := refusal(connect(tc.from, tc.to, 0x02))
		if len(out) != tc.head+20 {
			t.Fatalf("%s: %x", tc.from, out)
		}
		from, to := netip.MustParseAddrPort(tc.from), netip.MustParseAddrPort(tc.to)
		if !bytes.Equal(out[tc.addr:tc.head], append(to.Addr().AsSlice(), from.Addr().AsSlice()...)) {
			t.Errorf("%s: addresses %x", tc.from, out[tc.addr:tc.head])
		}
		s := out[tc.head:]
		if binary.BigEndian.Uint16(s) != to.Port() || binary.BigEndian.Uint16(s[2:]) != from.Port() ||
			binary.BigEndian.Uint32(s[8:]) != 0 || s[13] != 0x14 { // the sequence number wraps
			t.Errorf("%s: segment %x", tc.from, s)
		}
		// A correct checksum makes the sum over everything zero.
		if checksum(6+20, out[tc.addr:]) != 0 || tc.head == 20 && checksum(0, out[:20]) != 0 {
			t.Errorf("%s: checksums of %x", tc.from, out)
		}
	}
	udp := connect("192.0.2.1:1", "1.1.1.1:2", 0x02)
	udp[9] = 17
	fragment := connect("192.0.2.1:1", "1.1.1.1:2", 0x02)
	fragment[7] = 1
	options := connect("192.0.2.1:1", "1.1.1.1:2", 0x02)
	options[0] = 0x4f
	for name, p := range map[string][]byte{
		"answer": connect("192.0.2.1:1", "1.1.1.1:2", 0x12), "data": connect("192.0.2.1:1", "1.1.1.1:2", 0x10),
		"udp": udp, "fragment": fragment, "short": udp[:10], "header past the end": options, "empty": nil,
	} {
		if _, out := refusal(p); out != nil {
			t.Errorf("%s was answered: %x", name, out)
		}
	}
}

type fakeTun struct {
	tun.Tun
	in      chan []byte
	written [][]byte
	closed  bool
}

func (f *fakeTun) ReadPacket(b []byte) ([]byte, error) {
	p, ok := <-f.in
	if !ok {
		return nil, io.EOF
	}
	return b[:copy(b, p)], nil
}

func (f *fakeTun) WritePacket(header, _ []byte) error {
	if f.closed {
		return io.ErrClosedPipe
	}
	f.written = append(f.written, header)
	return nil
}

func (f *fakeTun) Close() error { f.closed = true; close(f.in); return nil }

func TestConnectionsAreRefusedWhenTheHoldEnds(t *testing.T) {
	f := &fakeTun{in: make(chan []byte)}
	r := refuse(f)
	first := connect("192.0.2.1:1", "1.1.1.1:443", 0x02)
	for _, p := range [][]byte{first, first, connect("192.0.2.1:2", "1.1.1.1:443", 0x02), connect("192.0.2.1:3", "1.1.1.1:443", 0x10)} {
		f.in <- p
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		r.mu.Lock()
		n := len(r.answers)
		r.mu.Unlock()
		if n == 2 || time.Now().After(deadline) {
			break
		}
	}
	if len(f.written) != 0 {
		t.Fatal("refused while traffic is held: programs would give up")
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if len(f.written) != 2 || !f.closed {
		t.Fatalf("%d refused, closed %v", len(f.written), f.closed)
	}
}
