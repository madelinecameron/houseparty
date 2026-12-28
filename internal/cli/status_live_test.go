package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/livestatus"
	"github.com/madelinecameron/houseparty/internal/mcp"
	"github.com/madelinecameron/houseparty/internal/secrets"
)

const exampleRegistry = "../../examples/registry"

// isolateStatus keeps status off this machine's tailnet, providers and metrics
// store, and fixes the clock.
func isolateStatus(t *testing.T) {
	t.Helper()
	isolatedHome(t)
	t.Setenv("PATH", t.TempDir())
	for _, name := range livestatus.SourceEnv() {
		t.Setenv(name, "")
	}
	now := time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)
	was := livestatus.Now
	livestatus.Now = func() time.Time { return now }
	t.Cleanup(func() { livestatus.Now = was })
}

func statusCtx(t *testing.T, regPath string, asJSON bool) (*Context, *bytes.Buffer) {
	t.Helper()
	isolateStatus(t)
	var out bytes.Buffer
	return &Context{Cfg: &config.Config{RegistryPath: regPath}, Out: &out, Err: &out, JSON: asJSON}, &out
}

// The fixtures were captured from the report before it grew observations.
func TestPreChangeStatusJSONStaysReadable(t *testing.T) {
	ctx, out := statusCtx(t, exampleRegistry, true)
	if err := runStatus(ctx, nil); err != nil {
		t.Fatal(err)
	}
	type old struct {
		Findings   []json.RawMessage `json:"findings"`
		Unchecked  []string          `json:"unchecked"`
		SourcesRun []string          `json:"sources_run"`
	}
	read := func(b []byte) old {
		var o old
		if err := json.Unmarshal(b, &o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	want, err := os.ReadFile("testdata/status/pre220_status.json")
	if err != nil {
		t.Fatal(err)
	}
	a, b := read(want), read(out.Bytes())
	if len(a.Findings) != len(b.Findings) || strings.Join(a.Unchecked, "|") != strings.Join(b.Unchecked, "|") || len(a.SourcesRun) != len(b.SourcesRun) {
		t.Errorf("existing fields changed:\nwant %s\ngot  %s", want, out.Bytes())
	}
	var full map[string]json.RawMessage
	json.Unmarshal(out.Bytes(), &full)
	for _, k := range []string{"findings", "unchecked", "sources_run", "observations", "check_gaps"} {
		if _, ok := full[k]; !ok {
			t.Errorf("missing field %q", k)
		}
	}
}

func TestScopedStatusKeepsItsErrors(t *testing.T) {
	ctx, _ := statusCtx(t, exampleRegistry, false)
	if err := runStatus(ctx, []string{"acme", "prod", "web"}); err == nil || err.Error() != errWholeEnv("status").Error() {
		t.Errorf("err = %v", err)
	}
	if err := runStatus(ctx, []string{"nope"}); err == nil {
		t.Error("an unknown project must still be an error")
	}
}

func TestLsJSONKeepsItsInventoryContract(t *testing.T) {
	isolatedHome(t)
	var out bytes.Buffer
	ctx := &Context{Cfg: &config.Config{RegistryPath: exampleRegistry}, Out: &out, Err: &out, JSON: true}
	if err := runLs(ctx, nil); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/status/pre220_ls.json")
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(exampleRegistry)
	norm := func(b []byte) string {
		s := regexp.MustCompile(`"source_file": "[^"]*examples/registry/`).ReplaceAllString(string(b), `"source_file": "`)
		return strings.ReplaceAll(s, abs, "")
	}
	if norm(want) != norm(out.Bytes()) {
		t.Errorf("ls --json changed:\n%s", out.String())
	}
}

const (
	recordUnit    = "weekly-backup@record.service"
	preflightUnit = "weekly-backup@preflight.service"
	mondayTimer   = "weekly-backup.timer"
)

// mondayRegistry is shaped like a scheduled service, with
// sentinel secrets and deployment configuration in it.
func mondayRegistry(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "example-ops"), 0o755)
	manifest := `project: example-ops
env: prod
machines:
  - name: example-ops-prod-main
    class: infra
    provider: physical
services:
  - name: weekly-backup
    machine: example-ops-prod-main
    role: cron
    connect: ssh
    host: 198.51.100.12
    user: root
    logs: {unit: ` + recordUnit + `}
    connection_secret: op://SENTINEL-SECRET/x
    secrets:
      DATABASE_PASSWORD: vault://secret/SENTINEL-VAULT#database_password
    env:
      K: SENTINEL-ENV
    deploy:
      method: files
      checkout: ~/SENTINEL-CHECKOUT
      path: /run/SENTINEL-PATH
      after: SENTINEL-AFTER
`
	if err := os.WriteFile(filepath.Join(root, "example-ops", "prod.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

// telemetryStore serves the fleet telemetry for one fixed minute: the Monday
// timer starts trigger, and the preflight unit is active.
func telemetryStore(t *testing.T, trigger string) string {
	t.Helper()
	const sample = "1894006740" // 2030-01-07T08:59:00Z
	vec := func(rows ...string) string {
		return `{"status":"success","data":{"resultType":"vector","result":[` + strings.Join(rows, ",") + `]}}`
	}
	row := func(labels, v string) string { return `{"metric":{` + labels + `},"value":[1766307600,"` + v + `"]}` }
	m := `"machine":"example-ops-prod-main"`
	unit := func(n, state string) string { return m + `,"name":"` + n + `","state":"` + state + `"` }
	answers := map[string]string{
		"last_over_time(node_systemd_unit_state[1h]) == 1": vec(
			row(unit("ssh.service", "active"), "1"), row(unit(mondayTimer, "active"), "1"), row(unit(preflightUnit, "active"), "1")),
		"tlast_over_time(node_systemd_unit_state[1h])": vec(
			row(unit("ssh.service", "active"), sample), row(unit(mondayTimer, "active"), sample), row(unit(preflightUnit, "active"), sample)),
		"tlast_over_time(fleet_unit_installed[1h])": vec(row(m+`,"unit":"`+mondayTimer+`"`, sample)),
		"tlast_over_time(fleet_timer_trigger_info[1h])": vec(
			row(m+`,"timer":"`+mondayTimer+`","unit":"`+trigger+`"`, sample)),
		"last_over_time(node_systemd_timer_last_trigger_seconds[1h])":  vec(row(m+`,"name":"`+mondayTimer+`"`, "1894003200")),
		"tlast_over_time(node_systemd_timer_last_trigger_seconds[1h])": vec(row(m+`,"name":"`+mondayTimer+`"`, sample)),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := answers[r.URL.Query().Get("query")]
		if !ok {
			t.Errorf("unexpected query %q", r.URL.Query().Get("query"))
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// statusViaMCP runs the houseparty_status tool and returns its report.
func statusViaMCP(t *testing.T, regPath string) map[string]json.RawMessage {
	t.Helper()
	s := &mcp.Server{Cfg: &config.Config{RegistryPath: regPath}, Resolver: secrets.Default(), Version: "test"}
	var out bytes.Buffer
	in := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"houseparty_status","arguments":{}}}` + "\n"
	if err := s.Serve(strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil || len(resp.Result.Content) == 0 {
		t.Fatalf("mcp answer: %v %s", err, out.String())
	}
	var rep map[string]json.RawMessage
	if err := json.Unmarshal([]byte(resp.Result.Content[0].Text), &rep); err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestStatusInterfacesCarryTheSameObservations(t *testing.T) {
	for _, trigger := range []string{recordUnit, preflightUnit} {
		t.Run(trigger, func(t *testing.T) {
			reg := mondayRegistry(t)
			ctx, jsonOut := statusCtx(t, reg, true)
			t.Setenv("HOUSEPARTY_METRICS_URL", telemetryStore(t, trigger))
			if err := runStatus(ctx, nil); err != nil {
				t.Fatal(err)
			}
			var cliRep map[string]json.RawMessage
			if err := json.Unmarshal(jsonOut.Bytes(), &cliRep); err != nil {
				t.Fatalf("%v\n%s", err, jsonOut.String())
			}
			mcpRep := statusViaMCP(t, reg)
			for _, k := range []string{"observations", "check_gaps"} {
				if string(cliRep[k]) != string(mcpRep[k]) {
					t.Errorf("%s differ:\ncli %s\nmcp %s", k, cliRep[k], mcpRep[k])
				}
			}
			var obs []map[string]any
			json.Unmarshal(cliRep["observations"], &obs)
			var job map[string]any
			for _, o := range obs {
				if o["kind"] == "job" && o["ref"] == "example-ops/prod/weekly-backup" {
					job = o
				}
			}
			if job == nil {
				t.Fatalf("no job observation: %s", cliRep["observations"])
			}
			if job["registered_unit"] != recordUnit {
				t.Errorf("registered_unit = %v", job["registered_unit"])
			}
			wantTarget := trigger == recordUnit
			if (job["target"] == recordUnit) != wantTarget || job["target"] == preflightUnit {
				t.Errorf("trigger %s: job = %v", trigger, job)
			}

			// Human output shows the same distinctions.
			humanCtx, human := statusCtx(t, reg, false)
			t.Setenv("HOUSEPARTY_METRICS_URL", telemetryStore(t, trigger))
			runStatus(humanCtx, nil)
			line := ""
			for _, l := range strings.Split(human.String(), "\n") {
				if strings.HasPrefix(l, "job example-ops/prod/weekly-backup") {
					line = l
				}
			}
			for _, k := range []string{"state", "availability", "source", "freshness", "target", "last_trigger", "execution", "registered_unit"} {
				if v, ok := job[k].(string); ok && !strings.Contains(line, k+"="+v) {
					t.Errorf("human line lacks %s=%s: %q", k, v, line)
				}
			}
			if wantTarget && !strings.Contains(line, "target="+recordUnit) || strings.Contains(line, "target="+preflightUnit) {
				t.Errorf("human line = %q", line)
			}
		})
	}
}

func TestStatusOutputCarriesNoSentinels(t *testing.T) {
	reg := mondayRegistry(t)
	// A gateway whose failure body and a store whose address carry credentials.
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "SENTINEL-GATEWAY-BODY", http.StatusInternalServerError)
	}))
	defer gw.Close()
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "SENTINEL-STORE-BODY", http.StatusInternalServerError)
	}))
	defer store.Close()
	setup := func(t *testing.T) {
		t.Setenv("CLAWBAND_URL", gw.URL)
		t.Setenv("CLAWBAND_TOKEN", "SENTINEL-CLAWBAND-TOKEN")
		t.Setenv("HOUSEPARTY_METRICS_URL", strings.Replace(store.URL, "http://", "http://user:SENTINEL-PASS@", 1))
	}
	for _, asJSON := range []bool{true, false} {
		ctx, out := statusCtx(t, reg, asJSON)
		setup(t)
		if err := runStatus(ctx, nil); err != nil {
			t.Fatal(err)
		}
		s := out.String()
		if strings.Contains(s, "SENTINEL") || strings.Contains(s, "op://") || strings.Contains(s, "vault://") {
			t.Errorf("json=%v leaked:\n%s", asJSON, s)
		}
		if !strings.Contains(s, "clawband") {
			t.Errorf("json=%v: the failed gateway should be named as unchecked:\n%s", asJSON, s)
		}
	}
	// And through MCP.
	isolateStatus(t)
	setup(t)
	rep, _ := json.Marshal(statusViaMCP(t, reg))
	if strings.Contains(string(rep), "SENTINEL") || strings.Contains(string(rep), "vault://") {
		t.Errorf("mcp leaked: %s", rep)
	}
}
