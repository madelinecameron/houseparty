// Package metrics pushes one sample per deploy to a Prometheus-format import
// endpoint such as VictoriaMetrics'. It is best effort: the deploy log and
// poppy hold the record; this only feeds trends.
//
// Each deploy writes two samples, both stamped with the deploy's start time:
//
//	houseparty_deploy_timestamp_seconds{project,env,service,outcome}  when it started, in Unix seconds
//	houseparty_deploy_duration_seconds{project,env,service,outcome}   how long it took
//
// outcome is ok, failed, or rolled_back: the deploy failed its health check
// and houseparty put the previous revision back. Count every failed deploy
// with outcome!="ok".
//
// Neither is a counter. One sample is one deploy, so deploys are counted with
// count_over_time, never rate or increase:
//
//	sum by (project, env, service) (count_over_time(houseparty_deploy_timestamp_seconds[7d]))
//	sum(count_over_time(houseparty_deploy_timestamp_seconds{outcome!="ok"}[1d]))
//	max by (project, env, service) (last_over_time(houseparty_deploy_timestamp_seconds{outcome="ok"}[30d]))
//
// A successful deploy of a GitHub source with a known revision also writes
//
//	houseparty_deploy_main_ahead_commits{project,env,service}  commits on the source branch it does not ship
//
// and, when it ships pull requests the previous deploy did not, one
// histogram of their merge-to-deploy waits, for this deploy alone:
//
//	houseparty_pr_merge_to_deploy_seconds_bucket{project,env,le}
//	houseparty_pr_merge_to_deploy_seconds_sum{project,env}
//	houseparty_pr_merge_to_deploy_seconds_count{project,env}
//
// Each sample counts only that deploy's pull requests, so sum the samples
// over the window before taking a quantile:
//
//	histogram_quantile(0.5, sum by (le) (sum_over_time(houseparty_pr_merge_to_deploy_seconds_bucket[30d])))
//	sum(sum_over_time(houseparty_pr_merge_to_deploy_seconds_count[7d]))
//
// A deploy run with --watch writes one more sample when its watch ends,
// stamped with that time:
//
//	houseparty_deploy_watch_total{project,env,service,result}  1
//
// result is passed, failed, rolled_back, rollback_failed or inconclusive.
// Like the others it is one sample per watch, not a running counter:
//
//	sum by (result) (count_over_time(houseparty_deploy_watch_total[7d]))
//
// A restart or deploy that drains the service first writes two samples,
// stamped with when the drain ended:
//
//	houseparty_drain_total{project,env,service,result}         1
//	houseparty_drain_wait_seconds{project,env,service,result}  how long it waited
//
// result is ready, exited, timeout or no_answer:
//
//	sum by (service, result) (count_over_time(houseparty_drain_total[7d]))
//	max by (service) (max_over_time(houseparty_drain_wait_seconds[7d]))
package metrics

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
)

// URLEnv names the base URL of the metrics store.
const URLEnv = "HOUSEPARTY_METRICS_URL"

// URL is the store to push to: URLEnv when set, otherwise what lookup returns.
func URL(lookup func() (string, error)) (string, error) {
	if u := strings.TrimSpace(os.Getenv(URLEnv)); u != "" {
		return u, nil
	}
	u, err := lookup()
	if err != nil {
		return "", fmt.Errorf("%s is unset and the metrics store could not be found: %w", URLEnv, err)
	}
	return u, nil
}

// Timeout bounds one push, so a slow store never slows a deploy.
const Timeout = 2 * time.Second

// Lines renders a deploy as Prometheus text exposition lines.
func Lines(r history.Record) string {
	outcome := r.Outcome()
	labels := fmt.Sprintf(`project="%s",env="%s",service="%s",outcome="%s"`,
		escape(r.Project), escape(r.Env), escape(r.Service), outcome)
	ms := r.Time.UnixMilli()
	return fmt.Sprintf("houseparty_deploy_timestamp_seconds{%s} %d %d\nhouseparty_deploy_duration_seconds{%s} %g %d\n",
		labels, r.Time.Unix(), ms, labels, r.Duration.Seconds(), ms)
}

// Buckets are the merge-to-deploy histogram's upper bounds in seconds: five
// minutes, an hour, six hours, a day, three days and a week.
var Buckets = []float64{300, 3600, 21600, 86400, 259200, 604800}

// LeadTimeLines renders what leadtime measured for a deploy, stamped with the
// deploy's start time. A nil report renders nothing.
func LeadTimeLines(r history.Record, lt *leadtime.Report) string {
	if lt == nil {
		return ""
	}
	ms := r.Time.UnixMilli()
	var b strings.Builder
	fmt.Fprintf(&b, "houseparty_deploy_main_ahead_commits{project=\"%s\",env=\"%s\",service=\"%s\"} %d %d\n",
		escape(r.Project), escape(r.Env), escape(r.Service), lt.Ahead, ms)
	if len(lt.MergeToDeploy) == 0 {
		return b.String()
	}
	labels := fmt.Sprintf(`project="%s",env="%s"`, escape(r.Project), escape(r.Env))
	sum := 0.0
	for _, w := range lt.MergeToDeploy {
		sum += w.Seconds()
	}
	for _, le := range Buckets {
		n := 0
		for _, w := range lt.MergeToDeploy {
			if w.Seconds() <= le {
				n++
			}
		}
		fmt.Fprintf(&b, "houseparty_pr_merge_to_deploy_seconds_bucket{%s,le=\"%g\"} %d %d\n", labels, le, n, ms)
	}
	fmt.Fprintf(&b, "houseparty_pr_merge_to_deploy_seconds_bucket{%s,le=\"+Inf\"} %d %d\n", labels, len(lt.MergeToDeploy), ms)
	fmt.Fprintf(&b, "houseparty_pr_merge_to_deploy_seconds_sum{%s} %g %d\n", labels, sum, ms)
	fmt.Fprintf(&b, "houseparty_pr_merge_to_deploy_seconds_count{%s} %d %d\n", labels, len(lt.MergeToDeploy), ms)
	return b.String()
}

// WatchLines renders the result of a watch record.
func WatchLines(r history.Record) string {
	return fmt.Sprintf("houseparty_deploy_watch_total{project=\"%s\",env=\"%s\",service=\"%s\",result=\"%s\"} 1 %d\n",
		escape(r.Project), escape(r.Env), escape(r.Service), escape(r.Result), r.Time.UnixMilli())
}

// Drain is one drain before a restart or deploy.
type Drain struct {
	Project, Env, Service, Result string
	Waited                        time.Duration
	Time                          time.Time
}

// DrainLines renders a drain's samples.
func DrainLines(d Drain) string {
	labels := fmt.Sprintf(`project="%s",env="%s",service="%s",result="%s"`,
		escape(d.Project), escape(d.Env), escape(d.Service), escape(d.Result))
	ms := d.Time.UnixMilli()
	return fmt.Sprintf("houseparty_drain_total{%s} 1 %d\nhouseparty_drain_wait_seconds{%s} %g %d\n",
		labels, ms, labels, d.Waited.Seconds(), ms)
}

// PushDrain sends a drain's samples to base.
func PushDrain(ctx context.Context, client *http.Client, base string, d Drain) error {
	return post(ctx, client, base, DrainLines(d))
}

// Push sends a deploy's samples, and what leadtime measured for it when lt is
// not nil, to base's /api/v1/import/prometheus.
func Push(ctx context.Context, client *http.Client, base string, r history.Record, lt *leadtime.Report) error {
	return post(ctx, client, base, Lines(r)+LeadTimeLines(r, lt))
}

// PushWatch sends a watch record's sample to base.
func PushWatch(ctx context.Context, client *http.Client, base string, r history.Record) error {
	return post(ctx, client, base, WatchLines(r))
}

func post(ctx context.Context, client *http.Client, base, body string) error {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	url := strings.TrimRight(base, "/") + "/api/v1/import/prometheus"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "text/plain")
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("metrics push: %s %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

func escape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}
