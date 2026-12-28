// Package fleettelemetry reads systemd unit and timer state that the fleet's
// machines push to the metrics store.
// The caller resolves the store's address the way deploy pushes do, so reading
// needs no access beyond the one deploys already use.
package fleettelemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/reconcile"
)

// Timeout bounds the whole read, so status never hangs on the store.
const Timeout = 10 * time.Second

// window is how far back a sample may be and still be read. Each sample keeps
// its own time, so one older than the freshness limit is reported stale.
const window = "[1h]"

// Read returns what the store at base reports. A part that could not be read
// is named in Telemetry.Unread and the rest is kept. When nothing could be
// read it returns nil and a fixed reason that never names the store or its
// answer.
func Read(ctx context.Context, client *http.Client, base string) (*reconcile.Telemetry, string) {
	base = strings.TrimSpace(base)
	if base == "" {
		return nil, "no metrics store address"
	}
	if client == nil {
		client = http.DefaultClient
	}
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	q := func(expr string, labels ...string) ([]sample, error) { return query(ctx, client, base, expr, labels) }

	t := &reconcile.Telemetry{}
	fail := func(part string) { t.Unread = append(t.Unread, part) }

	if states, times, err := pair(q, `last_over_time(node_systemd_unit_state`+window+`) == 1`,
		`tlast_over_time(node_systemd_unit_state`+window+`)`, "machine", "name", "state"); err != nil {
		fail(reconcile.PartUnits)
	} else {
		for _, s := range states {
			t.Units = append(t.Units, reconcile.UnitReading{
				Machine: s.Metric["machine"], Unit: s.Metric["name"], State: s.Metric["state"], At: times[s.key]})
		}
	}

	if installed, err := q(`tlast_over_time(fleet_unit_installed`+window+`)`, "machine", "unit"); err != nil {
		fail(reconcile.PartInstalled)
	} else {
		for _, s := range installed {
			t.Installed = append(t.Installed, reconcile.UnitReading{
				Machine: s.Metric["machine"], Unit: s.Metric["unit"], At: seconds(s.Value)})
		}
	}

	triggers := map[[2]string]string{}
	if got, err := q(`tlast_over_time(fleet_timer_trigger_info`+window+`)`, "machine", "timer", "unit"); err != nil {
		fail(reconcile.PartTriggers)
	} else {
		for _, s := range got {
			triggers[[2]string{s.Metric["machine"], s.Metric["timer"]}] = s.Metric["unit"]
		}
	}

	if values, times, err := pair(q, `last_over_time(node_systemd_timer_last_trigger_seconds`+window+`)`,
		`tlast_over_time(node_systemd_timer_last_trigger_seconds`+window+`)`, "machine", "name"); err != nil {
		fail(reconcile.PartTimers)
	} else {
		for _, s := range values {
			r := reconcile.TimerReading{Machine: s.Metric["machine"], Timer: s.Metric["name"], At: times[s.key]}
			r.Trigger = triggers[[2]string{r.Machine, r.Timer}]
			if s.Value > 0 {
				r.LastTrigger = seconds(s.Value)
			}
			t.Timers = append(t.Timers, r)
		}
	}

	if len(t.Unread) == 4 {
		return nil, "fleet telemetry store did not answer"
	}
	sort.Strings(t.Unread)
	return t, ""
}

type sample struct {
	Metric map[string]string
	Value  float64
	key    string // the sample's identifying labels, for joining a time query to a value query
}

func seconds(v float64) time.Time { return time.Unix(int64(v), 0) }

// pair runs a query for values and a second for each sample's own time, and
// returns the times by sample key.
func pair(q func(string, ...string) ([]sample, error), values, times string, labels ...string) ([]sample, map[string]time.Time, error) {
	vs, err := q(values, labels...)
	if err != nil {
		return nil, nil, err
	}
	ts, err := q(times, labels...)
	if err != nil {
		return nil, nil, err
	}
	at := map[string]time.Time{}
	for _, s := range ts {
		at[s.key] = seconds(s.Value)
	}
	return vs, at, nil
}

// query runs an instant query. Anything but a well-formed vector whose samples
// carry the required labels and numeric values is an error: an empty answer
// from a failed read must not look like an empty fleet.
func query(ctx context.Context, client *http.Client, base, expr string, required []string) ([]sample, error) {
	u := strings.TrimRight(base, "/") + "/api/v1/query?query=" + url.QueryEscape(expr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	var body struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	if body.Status != "success" || body.Data.ResultType != "vector" {
		return nil, fmt.Errorf("not a successful vector")
	}
	out := make([]sample, 0, len(body.Data.Result))
	for _, r := range body.Data.Result {
		var key []string
		for _, l := range required {
			if r.Metric[l] == "" {
				return nil, fmt.Errorf("sample without label %s", l)
			}
			key = append(key, r.Metric[l])
		}
		str, ok := r.Value[1].(string)
		if !ok {
			return nil, fmt.Errorf("sample without a value")
		}
		v, err := strconv.ParseFloat(str, 64)
		if err != nil {
			return nil, err
		}
		out = append(out, sample{Metric: r.Metric, Value: v, key: strings.Join(key, "\x00")})
	}
	return out, nil
}
