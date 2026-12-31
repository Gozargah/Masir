package localdns

import (
	"runtime"
	"testing"
)

func TestListenAddress(t *testing.T) {
	want := "127.0.0.1:53"
	if runtime.GOOS == "linux" {
		want = "127.0.2.2:53"
	}
	if got := ListenAddress(); got != want {
		t.Fatalf("ListenAddress() = %q, want %q", got, want)
	}
}

func TestEndpoint(t *testing.T) {
	if got, loopback := endpoint("freebsd", "10.10.20.1/24"); got != "10.10.20.1:53" || loopback {
		t.Errorf("FreeBSD asks %s (loopback %v), want the gateway", got, loopback)
	}
	if got, loopback := endpoint("linux", "10.10.20.1/24"); got != ListenAddress() || !loopback {
		t.Errorf("Linux asks %s (loopback %v), want the listener", got, loopback)
	}
}
