package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/mcp"
)

func TestInventoryRejectsCredentialsInDeployEnv(t *testing.T) {
	for _, value := range []string{"postgres://demo:" + "sentinel@example.test/db", "env://SENTINEL", "line1\nline2"} {
		root := t.TempDir()
		dir := filepath.Join(root, "acme")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		manifest := "project: acme\nenv: dev\nservices:\n  - name: web\n    role: app\n    connect: ssh\n    host: example.test\n    deploy:\n      method: compose\n      path: /srv/acme\n      env:\n        DB: |-\n          " + strings.ReplaceAll(value, "\n", "\n          ") + "\n"
		if err := os.WriteFile(filepath.Join(dir, "dev.yaml"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, out := statusCtx(t, root, true)
		err := runLs(ctx, nil)
		if err == nil || !strings.Contains(err.Error(), "deploy.env") || strings.Contains(err.Error()+out.String(), value) {
			t.Fatalf("unexpected inventory response %v %q", err, out.String())
		}
		var response bytes.Buffer
		s := &mcp.Server{Cfg: ctx.Cfg, Version: "test"}
		input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"houseparty_ls","arguments":{}}}` + "\n"
		if err := s.Serve(strings.NewReader(input), &response); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(response.String(), "houseparty validate") || strings.Contains(response.String(), value) {
			t.Fatalf("unexpected MCP response %q", response.String())
		}
	}
}
