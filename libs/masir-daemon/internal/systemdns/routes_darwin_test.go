package systemdns

import (
	"context"
	"errors"
	"testing"
)

func TestDNSStartupRequiresOnlyLocalRoutes(t *testing.T) {
	err := checkRoutesWith(context.Background(), "utun10", []string{"1.1.1.1", "2606:4700:4700::1111"}, func(_ context.Context, path string, args ...string) ([]byte, error) {
		if path != "/sbin/route" {
			return nil, errors.New("connection timed out; no servers could be reached")
		}
		return []byte("interface: utun10\n"), nil
	})
	if err != nil {
		t.Fatalf("DNS startup depends on an external lookup: %v", err)
	}
}

func TestLoopbackDNSSkipsTunRoute(t *testing.T) {
	err := checkRoutesWith(context.Background(), "utun10", []string{"127.0.0.1"}, func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("loopback resolver must not be looked up in the route table")
		return nil, nil
	})
	if err != nil {
		t.Fatalf("loopback DNS rejected: %v", err)
	}
	if err := checkRoutesWith(context.Background(), "utun10", []string{"not-an-ip"}, func(context.Context, string, ...string) ([]byte, error) {
		return nil, nil
	}); err == nil {
		t.Fatal("invalid DNS address was accepted")
	}
	if err := checkRoutesWith(context.Background(), "", []string{"1.1.1.1"}, func(context.Context, string, ...string) ([]byte, error) {
		return []byte("interface: utun10\n"), nil
	}); err == nil {
		t.Fatal("empty TUN interface name was accepted")
	}
}
