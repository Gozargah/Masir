package analytics

import "testing"

func TestStackFingerprintIgnoresGoroutineAndArgs(t *testing.T) {
	a := []byte("goroutine 1 [running]:\nmain.foo(0xc0000100, 0x1)\n\t/Volumes/a/repo/libs/x.go:12 +0x1d\ngithub.com/Gozargah/Masir/libs/y.(*S).M(0xc0002)\n\t/Volumes/a/repo/apps/y.go:99 +0x2\n")
	b := []byte("goroutine 99 [running]:\nmain.foo(0xc0009999, 0x2)\n\t/Users/other/repo/libs/x.go:12 +0x2\ngithub.com/Gozargah/Masir/libs/y.(*S).M(0x123)\n\t/Users/other/repo/apps/y.go:99 +0x9\n")
	if StackFingerprint(a) != StackFingerprint(b) {
		t.Fatal("goroutine id, args or build root changed stack fingerprint")
	}
	c := []byte("goroutine 1 [running]:\nmain.foo(0xc0000100)\n\t/Volumes/a/repo/libs/x.go:13 +0x1d\n")
	if StackFingerprint(a) == StackFingerprint(c) {
		t.Fatal("different code location shared stack fingerprint")
	}
}

func TestStackFingerprintFallbackIsStable(t *testing.T) {
	a := []byte("goroutine 1 [running]:\ncreated by main.main in goroutine 1\n")
	b := []byte("goroutine 77 [running]:\ncreated by main.main in goroutine 9\n")
	if StackFingerprint(a) == "" || StackFingerprint(a) != StackFingerprint(b) {
		t.Fatalf("fallback fingerprints = %q, %q", StackFingerprint(a), StackFingerprint(b))
	}
}
