package registry

import "testing"

func TestOwnClaimsIPHostByAddress(t *testing.T) {
	o := Own([]*Env{{Project: "p", Env: "prod", Services: []*Service{{Name: "s", Host: "198.51.100.12"}}}})
	if _, ok := o.Host("100"); ok {
		t.Fatal("an IP host must not claim the node named after its first octet")
	}
	if _, ok := o.Node("core", []string{"198.51.100.12", "fd7a::1"}); !ok {
		t.Fatal("node with the claimed address not matched")
	}
	if _, ok := o.Node("core", []string{"198.51.100.13"}); ok {
		t.Fatal("node with another address matched")
	}
}

func TestOwnPrefersHostOverHealthHost(t *testing.T) {
	o := Own([]*Env{{Project: "p", Env: "prod", Services: []*Service{
		{Name: "probe", Health: &Health{HTTP: "https://api.tailnet.example.net:8443/healthz"}},
		{Name: "api", Host: "api"},
	}}})
	ref, ok := o.Host("api.tailnet.example.net")
	if !ok || ref.Service != "api" {
		t.Fatalf("got %+v %v, want the declared host (api)", ref, ok)
	}
}
