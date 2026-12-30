//go:build darwin || freebsd || linux || windows

package hold

import (
	"encoding/binary"
	"sync"
	"time"

	"github.com/xtls/xray-core/proxy/tun"
)

// refusing is a block that answers the TCP connections programs tried to open meanwhile,
// once it ends: refused. Their address goes away with it, so on macOS and FreeBSD they would
// hang until the program gives up, instead of trying again.
type refusing struct {
	tun.Tun
	mu      sync.Mutex
	answers map[string][]byte // by addresses and ports, as a program repeats its packet
	ending  bool              // answer at once: the routes still lead here for a moment
}

// maxAnswers bounds what a program that opens connections in a loop can add.
const maxAnswers = 4096

func refuse(t tun.Tun) *refusing {
	r := &refusing{Tun: t, answers: map[string][]byte{}}
	go func() {
		buf := make([]byte, 64<<10)
		for {
			p, err := t.ReadPacket(buf)
			if err != nil {
				return // closed
			}
			key, answer := refusal(p)
			r.mu.Lock()
			if answer != nil && r.ending {
				_ = t.WritePacket(answer, nil)
			} else if answer != nil && len(r.answers) < maxAnswers {
				r.answers[key] = answer
			}
			r.mu.Unlock()
		}
	}()
	return r
}

func (r *refusing) Close() error {
	r.mu.Lock()
	r.ending = true
	n := len(r.answers)
	for _, a := range r.answers {
		_ = r.Tun.WritePacket(a, nil)
	}
	r.mu.Unlock()
	if n > 0 {
		time.Sleep(20 * time.Millisecond) // the system reads them from the interface
	}
	return r.Tun.Close()
}

// refusal is the packet that refuses the connection p asks for, and what identifies that
// connection. It is nil when p is anything else.
func refusal(p []byte) (key string, answer []byte) {
	const tcp, syn, ack, rst = 6, 0x02, 0x10, 0x04
	if len(p) < 40 {
		return "", nil
	}
	var at, addr, size int // where TCP begins, and the two addresses with their size
	switch {
	case p[0]>>4 == 4 && p[9] == tcp && binary.BigEndian.Uint16(p[6:])&0x1fff == 0:
		at, addr, size = int(p[0]&0xf)*4, 12, 4
	case p[0]>>4 == 6 && p[6] == tcp:
		at, addr, size = 40, 8, 16
	default:
		return "", nil
	}
	if at < addr+2*size || len(p) < at+20 || p[at+13]&(syn|ack) != syn {
		return "", nil
	}
	from, to, in := p[addr:addr+size], p[addr+size:addr+2*size], p[at:]

	head := addr + 2*size // without options
	out := make([]byte, head+20)
	if size == 4 {
		out[0], out[8], out[9] = 0x45, 64, tcp
		binary.BigEndian.PutUint16(out[2:], uint16(len(out)))
	} else {
		out[0], out[6], out[7] = 0x60, tcp, 64
		binary.BigEndian.PutUint16(out[4:], 20)
	}
	copy(out[addr:], to)
	copy(out[addr+size:], from)
	if size == 4 {
		binary.BigEndian.PutUint16(out[10:], checksum(0, out[:head]))
	}
	t := out[head:]
	copy(t, in[2:4])
	copy(t[2:], in[:2])
	binary.BigEndian.PutUint32(t[8:], binary.BigEndian.Uint32(in[4:])+1)
	t[12], t[13] = 5<<4, rst|ack
	binary.BigEndian.PutUint16(t[16:], checksum(tcp+20, out[addr:])) // with the pseudo-header
	return string(p[addr:addr+2*size]) + string(in[:4]), out
}

// checksum is the Internet checksum of b, which has an even length, and of sum.
func checksum(sum uint32, b []byte) uint16 {
	for i := 0; i < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	for sum>>16 != 0 {
		sum = sum>>16 + sum&0xffff
	}
	return ^uint16(sum)
}
