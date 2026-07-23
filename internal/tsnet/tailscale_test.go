package tsnet

import "testing"

const sample = `{
  "MagicDNSSuffix": "tailnet.example.net",
  "Self": {"HostName":"my-laptop","DNSName":"my-laptop.tailnet.example.net.","OS":"macOS","TailscaleIPs":["198.51.100.9"],"Online":true},
  "Peer": {
    "key1": {"HostName":"acme-prod-web","DNSName":"acme-prod-web.tailnet.example.net.","OS":"linux","TailscaleIPs":["198.51.100.1"],"Tags":["tag:acme","tag:prod"],"Online":true},
    "key2": {"HostName":"acme-dev","DNSName":"acme-dev.tailnet.example.net.","TailscaleIPs":["198.51.100.2"],"Online":false}
  }
}`

func TestParseStatus(t *testing.T) {
	st, err := parseStatus([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if st.MagicDNSSuffix != "tailnet.example.net" {
		t.Fatalf("suffix = %q", st.MagicDNSSuffix)
	}
	if st.Self == nil || st.Self.Host != "my-laptop" {
		t.Fatalf("self = %+v", st.Self)
	}
	if len(st.Nodes) != 2 {
		t.Fatalf("want 2 peers, got %d", len(st.Nodes))
	}
}

func TestLookupByShortAndFQDN(t *testing.T) {
	st, _ := parseStatus([]byte(sample))
	n := st.Lookup("acme-prod-web")
	if n == nil || !n.Online {
		t.Fatalf("lookup short failed: %+v", n)
	}
	if got := st.Lookup("acme-prod-web.tailnet.example.net"); got == nil {
		t.Fatal("lookup by fqdn failed")
	}
	// DNSName should be trimmed of the trailing dot.
	if n.DNSName != "acme-prod-web.tailnet.example.net" {
		t.Fatalf("dnsname = %q", n.DNSName)
	}
	if st.Lookup("nonexistent") != nil {
		t.Fatal("expected nil for unknown host")
	}
}
