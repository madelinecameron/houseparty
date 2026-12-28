// Package health probes a service's declared health check: an HTTP endpoint
// that must answer 2xx, a TCP address that must accept, or a shell command
// that must exit 0.
package health

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/madelinecameron/houseparty/internal/registry"
)

// Runner runs a health.cmd and returns its error. The caller decides where it
// runs: on the box for services reached over ssh.
type Runner func(cmd string) error

// probeTimeout bounds one attempt.
const probeTimeout = 5 * time.Second

// Once runs every check h declares and returns the first failure.
func Once(ctx context.Context, h *registry.Health, run Runner) error {
	if h == nil || (h.HTTP == "" && h.TCP == "" && h.Cmd == "") {
		return errors.New("no health check declared")
	}
	if h.HTTP != "" {
		if err := probeHTTP(ctx, h.HTTP); err != nil {
			return err
		}
	}
	if h.TCP != "" {
		d := net.Dialer{Timeout: probeTimeout}
		c, err := d.DialContext(ctx, "tcp", h.TCP)
		if err != nil {
			return fmt.Errorf("tcp %s: %w", h.TCP, err)
		}
		c.Close()
	}
	if h.Cmd != "" {
		if run == nil {
			return fmt.Errorf("cmd %q: no way to run it", h.Cmd)
		}
		if err := run(h.Cmd); err != nil {
			return fmt.Errorf("cmd %q: %w", h.Cmd, err)
		}
	}
	return nil
}

func probeHTTP(ctx context.Context, url string) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("http %s: %w", url, err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("http %s: %w", url, err)
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("http %s: %s", url, resp.Status)
	}
	return nil
}

// Wait probes until the service is healthy or within has passed, sleeping
// every between attempts, and returns the last failure. A freshly restarted
// service often needs a few seconds before it answers.
func Wait(ctx context.Context, h *registry.Health, run Runner, within, every time.Duration) error {
	deadline := time.Now().Add(within)
	for {
		err := Once(ctx, h, run)
		if err == nil {
			return nil
		}
		if !time.Now().Add(every).Before(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(every):
		}
	}
}
