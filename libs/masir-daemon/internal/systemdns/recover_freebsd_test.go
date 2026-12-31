package systemdns

import (
	"fmt"
	"testing"
)

func TestWrittenNetworks(t *testing.T) {
	const table = `Routing tables (fib: 1)

Internet:
Destination        Gateway            Flags         Netif Expire
default            192.0.2.1          UGS             em0
192.0.2.0/24       link#1             US              em0
192.0.2.7          link#2             UHS             lo0
198.51.100.0/24    link#3             U               em1

Internet6:
Destination                       Gateway                       Flags         Netif Expire
fe80::%em0/64                     link#1                        US              em0
fe80::%em1/64                     link#3                        U               em1
`
	got := ""
	for _, n := range writtenNetworks(table) {
		got += fmt.Sprintf("%s on %s\n", n.prefix, n.iface)
	}
	if got != "192.0.2.0/24 on em0\nfe80::/64 on em0\n" {
		t.Error(got)
	}
}
