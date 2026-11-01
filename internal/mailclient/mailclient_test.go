package mailclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFromEnvNeedsAToken(t *testing.T) {
	t.Setenv(TokenEnv, "")
	if _, err := FromEnv(); !errors.Is(err, ErrNoToken) {
		t.Fatalf("err = %v, want ErrNoToken", err)
	}
}

func TestFromEnvSendsTheKey(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.Write([]byte(`{"address":"agent:example"}`))
	}))
	defer srv.Close()
	t.Setenv(URLEnv, srv.URL)
	t.Setenv(TokenEnv, "mbx_example")

	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Whoami(context.Background()); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer mbx_example" {
		t.Errorf("Authorization = %q", auth)
	}
}
