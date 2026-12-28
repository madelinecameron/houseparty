package cli

import (
	"errors"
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

func TestEnsureAuthKeyKeepsAGivenKey(t *testing.T) {
	stubMint(t, func([]string, string) (string, error) {
		t.Fatal("minted although a key was given")
		return "", nil
	})
	a := provisionArgs{authKey: "tskey-given", bootstrap: "script"}
	if err := ensureAuthKey(&a); err != nil {
		t.Fatal(err)
	}
	if a.authKey != "tskey-given" || a.bootstrap != "script" {
		t.Fatalf("args changed: %+v", a)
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
