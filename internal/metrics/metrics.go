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
)

// URLEnv names the base URL of the metrics store. Unset means DefaultURL.
const URLEnv = "HOUSEPARTY_METRICS_URL"

// DefaultURL is a placeholder metrics endpoint.
const DefaultURL = "https://metrics.example.invalid:8428"

// URL is the store to push to: URLEnv when set, otherwise DefaultURL.
func URL() string {
	if u := strings.TrimSpace(os.Getenv(URLEnv)); u != "" {
		return u
	}
	return DefaultURL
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

// Push sends a deploy's samples to base's /api/v1/import/prometheus.
func Push(ctx context.Context, client *http.Client, base string, r history.Record) error {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	url := strings.TrimRight(base, "/") + "/api/v1/import/prometheus"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(Lines(r)))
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
