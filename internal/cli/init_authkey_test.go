package cli

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/stack"
)

func stubMint(t *testing.T, fn func(tags []string, host string) (string, error)) {
	t.Helper()
	old := mintAuthKey
	mintAuthKey = fn
	t.Cleanup(func() { mintAuthKey = old })
}

func TestInitPreviewLeavesDiskUntouched(t *testing.T) {
	t.Setenv("TS_AUTHKEY", "fixture-environment")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"offline", nil},
		{"cloud", []string{"--provision", "hetzner", "--ts-authkey", "fixture-flag"}},
		{"machine", []string{"--stack", "devbox", "--provision", "proxmox"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			ctx, out := initCtx(t, root)
			args := []string{"demo", "dev", "--out", filepath.Join(root, "generated")}
			if err := runInit(ctx, append(args, tc.args...)); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Errorf("preview changed the registry or output directory: %v, %v", entries, err)
			}
			if strings.Contains(out.String(), "fixture-") || strings.Contains(out.String(), "wrote ") {
				t.Error("preview printed a credential or reported a write")
			}
			if !strings.Contains(out.String(), "would write") {
				t.Error("missing preview of local files")
			}
		})
	}
}

type initTransport func(*http.Request) (*http.Response, error)

func (f initTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestInitKeepsKeysOutOfLocalFiles(t *testing.T) {
	noProviderEnv(t)
	t.Setenv("HETZNER_TOKEN", "fixture-provider")
	stubMint(t, func([]string, string) (string, error) { return "fixture-minted", nil })
	for _, tc := range []struct {
		name, env, flag, want string
	}{
		{"offline", "fixture-env", "fixture-flag", ""},
		{"environment", "fixture-env", "", "fixture-env"},
		{"flag wins", "fixture-env", "fixture-flag", "fixture-flag"},
		{"minted", "", "", "fixture-minted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TS_AUTHKEY", tc.env)
			root := t.TempDir()
			ctx, out := initCtx(t, root)
			ctx.DryRun = false
			dir := filepath.Join(root, "generated")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(dir, "demo-dev-bootstrap.sh")
			if err := os.WriteFile(script, []byte("previous"), 0o755); err != nil {
				t.Fatal(err)
			}
			args := []string{"demo", "dev", "--out", dir}
			if tc.flag != "" {
				args = append(args, "--ts-authkey", tc.flag)
			}
			if tc.want != "" {
				args = append(args, "--provision", "hetzner")
			}
			var sent struct {
				Bootstrap string `json:"user_data"`
			}
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			http.DefaultTransport = initTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/servers" || tc.want == "" {
					return nil, errors.New("unexpected provider request")
				}
				if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader(`{"server":{"id":123}}`))}, nil
			})
			if err := runInit(ctx, args); err != nil {
				t.Fatal(err)
			}
			if tc.want != "" && !strings.Contains(sent.Bootstrap, `--authkey="`+tc.want+`"`) {
				t.Error("provider bootstrap missing expected key")
			}
			if strings.Contains(out.String(), "fixture-") {
				t.Error("credential in command output")
			}
			info, err := os.Stat(script)
			if err != nil {
				t.Fatal(err)
			}
			if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
				t.Errorf("bootstrap mode = %o, want 0700", info.Mode().Perm())
			}
			for _, path := range []string{"generated/demo-dev-bootstrap.sh", "generated/demo-dev-docker-compose.yml", "generated/demo-dev-backup.sh", "demo/dev.yaml"} {
				data, err := os.ReadFile(filepath.Join(root, path))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(data), "fixture-") {
					t.Errorf("credential in %s", path)
				}
				if strings.HasSuffix(path, "bootstrap.sh") && !strings.Contains(string(data), `${TS_AUTHKEY:-}`) {
					t.Error("local bootstrap needs the runtime placeholder")
				}
			}
		})
	}
}

func TestInitManualProxmoxBootstrap(t *testing.T) {
	stubMint(t, func([]string, string) (string, error) {
		t.Fatal("minted a key for a deferred bootstrap")
		return "", nil
	})
	a := provisionArgs{}
	a.proxmox.SkipBootstrap = true
	a.renderWithKey = func(string) (string, error) {
		t.Fatal("rendered a key for a deferred bootstrap")
		return "", nil
	}
	for _, key := range []string{"", "fixture-key"} {
		a.authKey = key
		if err := ensureAuthKey(&a); err != nil {
			t.Fatal(err)
		}
	}
	ctx, out := initCtx(t, t.TempDir())
	if err := runInit(ctx, []string{"demo", "dev", "--provision", "proxmox", "--no-bootstrap"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "manual bootstrap") || strings.Contains(out.String(), "run the bootstrap over SSH") {
		t.Fatal("dry run must describe deferred setup")
	}
}

func TestEnsureAuthKeyKeepsAGivenKey(t *testing.T) {
	stubMint(t, func([]string, string) (string, error) {
		t.Fatal("minted although a key was given")
		return "", nil
	})
	a := provisionArgs{authKey: "tskey-given", renderWithKey: func(key string) (string, error) {
		return "script-" + key, nil
	}}
	if err := ensureAuthKey(&a); err != nil {
		t.Fatal(err)
	}
	if a.bootstrap != "script-tskey-given" {
		t.Fatal("the provider bootstrap must use the supplied key")
	}
}

func TestEnsureAuthKeyMintsForTheBoxTags(t *testing.T) {
	var gotTags []string
	stubMint(t, func(tags []string, host string) (string, error) {
		gotTags = tags
		return "tskey-minted", nil
	})
	st, err := stack.Load("devbox", "")
	if err != nil {
		t.Fatal(err)
	}
	vars := stack.Vars{Project: "globex", Env: "dev", Hostname: "globex-dev-machine", TSAuthKey: "${TS_AUTHKEY:-}", TSTags: "tag:dev-vm"}
	written, err := st.Render(vars)
	if err != nil {
		t.Fatal(err)
	}
	a := provisionArgs{
		host: "globex-dev-machine", tags: collectTags(st, "globex", "dev"),
		bootstrap: written.Bootstrap,
		renderWithKey: func(key string) (string, error) {
			v := vars
			v.TSAuthKey = key
			r, err := st.Render(v)
			if err != nil {
				return "", err
			}
			return r.Bootstrap, nil
		},
	}
	if err := ensureAuthKey(&a); err != nil {
		t.Fatal(err)
	}
	if len(gotTags) != 1 || gotTags[0] != "tag:dev-vm" {
		t.Fatalf("minted for %v, want only tag:dev-vm", gotTags)
	}
	if !strings.Contains(a.bootstrap, `TS_AUTH="tskey-minted"`) {
		t.Fatal("the bootstrap sent to the box does not carry the minted key")
	}
	if strings.Contains(written.Bootstrap, "tskey-minted") {
		t.Fatal("the minted key leaked into the written script")
	}
	if !strings.Contains(written.Bootstrap, `TS_AUTH="${TS_AUTHKEY:-}"`) {
		t.Fatal("the written script must default TS_AUTHKEY so set -u does not hide the error")
	}
}

func TestEnsureAuthKeyExplainsAFailedMint(t *testing.T) {
	stubMint(t, func([]string, string) (string, error) {
		return "", errors.New("requested tags [tag:dev-vm] are invalid or not permitted")
	})
	a := provisionArgs{renderWithKey: func(string) (string, error) { return "", nil }}
	err := ensureAuthKey(&a)
	if err == nil || !strings.Contains(err.Error(), "--ts-authkey") || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("err = %v", err)
	}
}
