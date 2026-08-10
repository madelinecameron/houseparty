package providers

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// vultrStub serves the two endpoints Provision touches and records the create
// payload it received.
func vultrStub(t *testing.T, createStatus int, createBody string) (*httptest.Server, *map[string]any) {
	t.Helper()
	got := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/os"):
			io.WriteString(w, `{"os":[
				{"id":215,"name":"Ubuntu 22.04 LTS x64","arch":"x64","family":"ubuntu"},
				{"id":1743,"name":"Ubuntu 24.04 LTS arm64","arch":"arm64","family":"ubuntu"},
				{"id":2284,"name":"Ubuntu 24.04 LTS x64","arch":"x64","family":"ubuntu"},
				{"id":477,"name":"Debian 12 x64","arch":"x64","family":"debian"}]}`)
		case strings.HasPrefix(r.URL.Path, "/instances"):
			body, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(body, &got); err != nil {
				t.Errorf("create payload is not JSON: %v", err)
			}
			w.WriteHeader(createStatus)
			io.WriteString(w, createBody)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	old := vultrAPI
	vultrAPI = srv.URL
	t.Cleanup(func() { vultrAPI = old; srv.Close() })
	return srv, &got
}

func TestVultrProvision(t *testing.T) {
	_, got := vultrStub(t, http.StatusAccepted,
		`{"instance":{"id":"00000000-0000-4000-8000-000000000005","main_ip":"0.0.0.0"}}`)

	res, err := Vultr{Token: "tok"}.Provision(ProvisionOpts{
		Name:      "acme-prod-web",
		UserData:  "#!/usr/bin/env bash\necho hi\n",
		SSHKeyIDs: []string{"key-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Provider != "vultr" || res.ID != "00000000-0000-4000-8000-000000000005" {
		t.Fatalf("result = %+v", res)
	}
	// 0.0.0.0 is Vultr's "not assigned yet", not a real address.
	if res.IPv4 != "" {
		t.Fatalf("placeholder IP should be reported as unknown, got %q", res.IPv4)
	}

	p := *got
	if p["plan"] != "vc2-1c-2gb" || p["region"] != "ewr" {
		t.Fatalf("defaults not applied: plan=%v region=%v", p["plan"], p["region"])
	}
	// The image slug must resolve to the x64 os_id, not the arm64 one.
	if p["os_id"] != float64(2284) {
		t.Fatalf("os_id = %v, want 2284 (Ubuntu 24.04 LTS x64)", p["os_id"])
	}
	// Vultr requires base64 user data; sending the raw script silently boots a
	// box that never runs the bootstrap.
	decoded, err := base64.StdEncoding.DecodeString(p["user_data"].(string))
	if err != nil {
		t.Fatalf("user_data is not base64: %v", err)
	}
	if string(decoded) != "#!/usr/bin/env bash\necho hi\n" {
		t.Fatalf("user_data round-trip = %q", decoded)
	}
}

func TestVultrProvisionSurfacesAPIError(t *testing.T) {
	vultrStub(t, http.StatusBadRequest, `{"error":"Plan not available in region","status":400}`)

	_, err := Vultr{Token: "tok"}.Provision(ProvisionOpts{Name: "box"})
	if err == nil || !strings.Contains(err.Error(), "Plan not available in region") {
		t.Fatalf("err = %v, want the provider's message", err)
	}
}

func TestVultrProvisionRequiresToken(t *testing.T) {
	if _, err := (Vultr{}).Provision(ProvisionOpts{Name: "box"}); err == nil {
		t.Fatal("expected an error without VULTR_API_KEY")
	}
}

func TestVultrNumericImageSkipsLookup(t *testing.T) {
	_, got := vultrStub(t, http.StatusAccepted, `{"instance":{"id":"i-1","main_ip":"203.0.113.41"}}`)

	res, err := Vultr{Token: "tok"}.Provision(ProvisionOpts{Name: "box", Image: "1743"})
	if err != nil {
		t.Fatal(err)
	}
	if res.IPv4 != "203.0.113.41" {
		t.Fatalf("ipv4 = %q", res.IPv4)
	}
	if (*got)["os_id"] != float64(1743) {
		t.Fatalf("explicit os_id not passed through: %v", (*got)["os_id"])
	}
}

func TestVultrUnknownImage(t *testing.T) {
	vultrStub(t, http.StatusAccepted, `{}`)

	_, err := Vultr{Token: "tok"}.Provision(ProvisionOpts{Name: "box", Image: "plan9-4"})
	if err == nil || !strings.Contains(err.Error(), "plan9-4") {
		t.Fatalf("err = %v, want an unmatched-image error", err)
	}
}

func TestVultrIsAProvisioner(t *testing.T) {
	var _ Provisioner = Vultr{}
	if _, ok := ProvisionDefaults("vultr"); !ok {
		t.Fatal("vultr should advertise provisioning defaults")
	}
	if _, ok := ProvisionDefaults("render"); ok {
		t.Fatal("render cannot provision yet")
	}
}
