package tskey

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func fakeAPI(t *testing.T, keyStatus int, keyBody string, got *map[string]any) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/oauth/token":
			if err := r.ParseForm(); err != nil || r.PostForm.Get("client_id") != "cid" || r.PostForm.Get("client_secret") != "csec" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"access_token":"tok"}`))
		case "/api/v2/tailnet/-/keys":
			if r.Header.Get("Authorization") != "Bearer tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if got != nil {
				_ = json.NewDecoder(r.Body).Decode(got)
			}
			w.WriteHeader(keyStatus)
			_, _ = w.Write([]byte(keyBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	old := API
	API = srv.URL
	t.Cleanup(func() { API = old })
}

func TestAuthKeyAsksForASingleUsePreauthorizedKey(t *testing.T) {
	var got map[string]any
	fakeAPI(t, http.StatusOK, `{"key":"tskey-auth-x"}`, &got)

	key, err := Minter{ClientID: "cid", ClientSecret: "csec"}.AuthKey(context.Background(), []string{"tag:dev-vm"}, "houseparty test")
	if err != nil {
		t.Fatal(err)
	}
	if key != "tskey-auth-x" {
		t.Fatalf("key = %q", key)
	}
	create := got["capabilities"].(map[string]any)["devices"].(map[string]any)["create"].(map[string]any)
	if create["reusable"] != false || create["preauthorized"] != true || create["ephemeral"] != false {
		t.Fatalf("create = %v", create)
	}
	if !reflect.DeepEqual(create["tags"], []any{"tag:dev-vm"}) {
		t.Fatalf("tags = %v", create["tags"])
	}
	if got["expirySeconds"] != float64(3600) {
		t.Fatalf("expirySeconds = %v", got["expirySeconds"])
	}
}

func TestAuthKeyReportsWhyTheTailnetRefused(t *testing.T) {
	fakeAPI(t, http.StatusBadRequest, `{"message":"requested tags [tag:dev-vm] are invalid or not permitted"}`, nil)

	_, err := Minter{ClientID: "cid", ClientSecret: "csec"}.AuthKey(context.Background(), []string{"tag:dev-vm"}, "x")
	if err == nil || !strings.Contains(err.Error(), "not permitted") {
		t.Fatalf("err = %v", err)
	}
}

func TestAuthKeyNeedsATag(t *testing.T) {
	if _, err := (Minter{}).AuthKey(context.Background(), nil, "x"); err == nil {
		t.Fatal("want an error for an untagged key")
	}
}
