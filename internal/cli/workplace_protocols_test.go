package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
)

const workplaceProtocolsFixture = `
tailnet: tailnet.example.net
services:
  - name: registry
    url: ssh://operator@registry-box.tailnet.example.net/srv/registry.git
    parameters:
      checkout: ~/registry
toolchain:
  tools:
    - name: houseparty
      version: v0.1.9
`

func TestWorkplaceProtocolsCommandReadsLocalManifest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workplace-protocols.yaml")
	if err := os.WriteFile(path, []byte(workplaceProtocolsFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx := &Context{Cfg: config.Defaults(), Out: &out, Err: &out}

	if err := runWorkplaceProtocols(ctx, []string{"--file", path}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"workplace protocols", "tailnet.example.net", "registry", "ssh://operator@registry-box.tailnet.example.net/srv/registry.git"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
}

func TestWorkplaceProtocolsCommandIsRegistered(t *testing.T) {
	command := lookup("workplace-protocols")
	if command == nil || command != cmdWorkplaceProtocols {
		t.Fatalf("lookup returned %#v", command)
	}
}
