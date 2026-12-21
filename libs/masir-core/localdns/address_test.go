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
