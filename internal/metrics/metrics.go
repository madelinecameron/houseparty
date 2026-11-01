// Package metrics pushes one sample per deploy to a Prometheus-format import
// endpoint such as VictoriaMetrics'. It is best effort: the deploy log and
// poppy hold the record; this only feeds trends.
package metrics

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/history"
)

// URLEnv names the base URL of the metrics store. Unset pushes nothing.
const URLEnv = "HOUSEPARTY_METRICS_URL"

// Timeout bounds one push, so a slow store never slows a deploy.
const Timeout = 2 * time.Second

// Lines renders a deploy as Prometheus text exposition lines. Each line
// carries this one deploy; readers sum them over a window.
func Lines(r history.Record) string {
	outcome := "ok"
	if !r.OK {
		outcome = "failed"
	}
	labels := fmt.Sprintf(`project="%s",env="%s",service="%s",outcome="%s"`,
		escape(r.Project), escape(r.Env), escape(r.Service), outcome)
	ms := r.Time.UnixMilli()
	return fmt.Sprintf("houseparty_deploy_total{%s} 1 %d\nhouseparty_deploy_duration_seconds{%s} %g %d\n",
		labels, ms, labels, r.Duration.Seconds(), ms)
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
