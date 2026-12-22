package netmgr

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestResolvConfParsing(t *testing.T) {
	info := ParseResolvConf("# comment\nnameserver 1.1.1.1\nnameserver 8.8.8.8\nnameserver 1.1.1.1\nsearch lan home.arpa\ndomain example.org\n")
	if len(info.Servers) != 2 || info.Servers[0] != "1.1.1.1" || info.Servers[1] != "8.8.8.8" {
		t.Fatalf("servers = %v", info.Servers)
	}
	if len(info.Search) != 3 || info.Search[1] != "home.arpa" {
		t.Fatalf("search = %v", info.Search)
	}
}

func TestParseIPConfigDNS(t *testing.T) {
	raw := `   DNS Servers . . . . . . . . . . . : 192.168.1.1
                                       8.8.8.8
   NetBIOS over Tcpip. . . . . . . . : Enabled
`
	got := parseIPConfigDNS(raw)
	if len(got) != 2 || got[0] != "192.168.1.1" || got[1] != "8.8.8.8" {
		t.Fatalf("dns = %v", got)
	}
}

func TestInterfacesAndCommands(t *testing.T) {
	eng := New()
	ifaces, err := eng.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	if len(ifaces) == 0 {
		t.Skip("no network interfaces on this host")
	}
	for _, iface := range ifaces {
		if iface.Name == "" || iface.Flags == nil || iface.Addrs == nil {
			t.Fatalf("incomplete interface: %+v", iface)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	routes := eng.Routes(ctx)
	if !routes.Available && routes.Error == "" {
		t.Fatalf("routes unavailable without an error: %+v", routes)
	}
	neigh := eng.Neighbors(ctx)
	if !neigh.Available && neigh.Error == "" {
		t.Fatalf("neighbors unavailable without an error: %+v", neigh)
	}
	dns := eng.DNS(ctx)
	if dns.Source == "" || dns.Servers == nil {
		t.Fatalf("dns = %+v", dns)
	}

	bad := eng.Ping(ctx, "-c 5 127.0.0.1", 1, 1)
	if bad.OK || !strings.Contains(bad.Error, "invalid host") {
		t.Fatalf("invalid host accepted: %+v", bad)
	}
	// Loopback ping may be blocked or ping may be missing; either outcome must
	// be reported honestly with a command line.
	p := eng.Ping(ctx, "127.0.0.1", 1, 1)
	if p.Command == "" || (p.OK && p.Error != "") {
		t.Fatalf("ping result: %+v", p)
	}
}
