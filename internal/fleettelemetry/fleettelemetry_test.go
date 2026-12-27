package fleettelemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/reconcile"
)

// store serves query_assumed.json by query text; override replaces a body.
func store(t *testing.T, override map[string]string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/query_assumed.json")
	if err != nil {
		t.Fatal(err)
	}
	var byQuery map[string]json.RawMessage
	if err := json.Unmarshal(raw, &byQuery); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		if body, ok := override[q]; ok {
			w.Write([]byte(body))
			return
		}
		res, ok := byQuery[q]
		if r.URL.Path != "/api/v1/query" || !ok {
			t.Errorf("unexpected %s", r.URL)
		}
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":` + string(res) + `}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

const timerValues = "last_over_time(node_systemd_timer_last_trigger_seconds[1h])"

func TestReadJoinsTimersToTheirInstalledTriggerAndKeepsSampleTimes(t *testing.T) {
	tel, why := Read(context.Background(), nil, store(t, nil))
	if tel == nil {
		t.Fatalf("not read: %s", why)
	}
	if len(tel.Unread) != 0 {
		t.Errorf("unread = %v", tel.Unread)
	}
	if len(tel.Timers) != 1 || tel.Timers[0].Trigger != "weekly-backup@record.service" ||
		tel.Timers[0].LastTrigger.Unix() != 1894003200 || tel.Timers[0].At != time.Unix(1894006860, 0) {
		t.Errorf("timers = %+v", tel.Timers)
	}
	// The record unit's sample is an hour older than the query that returned it.
	for _, u := range tel.Units {
		if u.Unit == "weekly-backup@record.service" && (u.State != "inactive" || u.At != time.Unix(1894003200, 0)) {
			t.Errorf("unit = %+v", u)
		}
	}
	if len(tel.Installed) != 1 || tel.Installed[0].At != time.Unix(1894006860, 0) {
		t.Errorf("installed = %+v", tel.Installed)
	}
}

func TestMalformedAnswersAreUnreadNotEmpty(t *testing.T) {
	for name, body := range map[string]string{
		"error status":   `{"status":"error","errorType":"bad_data","error":"SENTINEL"}`,
		"wrong type":     `{"status":"success","data":{"resultType":"matrix","result":[]}}`,
		"missing label":  `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"machine":"m"},"value":[1,"1"]}]}}`,
		"non-number":     `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"machine":"m","name":"n"},"value":[1,"x"]}]}}`,
		"html":           `<html>`,
		"not successful": ``,
	} {
		tel, _ := Read(context.Background(), nil, store(t, map[string]string{timerValues: body}))
		if tel == nil || len(tel.Timers) != 0 || len(tel.Unread) != 1 || tel.Unread[0] != reconcile.PartTimers {
			t.Errorf("%s: tel = %+v", name, tel)
		}
	}
}

func TestOneFailedPartKeepsTheRest(t *testing.T) {
	tel, _ := Read(context.Background(), nil, store(t, map[string]string{
		"tlast_over_time(fleet_timer_trigger_info[1h])": `{"status":"error"}`,
	}))
	if tel == nil || len(tel.Unread) != 1 || tel.Unread[0] != reconcile.PartTriggers || len(tel.Units) != 2 || len(tel.Timers) != 1 || tel.Timers[0].Trigger != "" {
		t.Errorf("tel = %+v", tel)
	}
}

func TestReadFailureNamesNeitherTheStoreNorItsAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "SENTINEL-BODY", http.StatusInternalServerError)
	}))
	defer srv.Close()
	tel, why := Read(context.Background(), nil, strings.Replace(srv.URL, "http://", "http://user:SENTINEL-PASS@", 1))
	if tel != nil || why == "" || strings.Contains(why, "SENTINEL") || strings.Contains(why, "127.0.0.1") {
		t.Errorf("tel=%v why=%q", tel, why)
	}
}

func TestNoStoreIsSkipped(t *testing.T) {
	if tel, why := Read(context.Background(), nil, ""); tel != nil || why == "" {
		t.Errorf("tel=%v why=%q", tel, why)
	}
}
