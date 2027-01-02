package systemdns

import (
	"context"
	"testing"
)

// It reads the actual adapters, whatever networks they are on, without changing them.
func TestNativeReadNetworkServers(t *testing.T) {
	adapters, err := readAdapters()
	if err != nil {
		t.Fatal(err)
	}
	if len(adapters) == 0 {
		t.Error("no adapters, not even the loopback one")
	}
	for _, a := range adapters {
		t.Logf("%+v", a)
		if a.name == "" {
			t.Errorf("an adapter without a name: %+v", a)
		}
	}
	servers, err := NetworkServers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range servers {
		if !s.Addr.IsValid() || s.Addr.Addr().IsLoopback() || s.Interface == "" {
			t.Errorf("unusable server %+v", s)
		}
	}
}
