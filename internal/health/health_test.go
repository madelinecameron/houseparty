package health

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestOnceChecksEveryDeclaredProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ok" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	if err := Once(ctx, &registry.Health{HTTP: srv.URL + "/ok"}, nil); err != nil {
		t.Errorf("2xx: %v", err)
	}
	if err := Once(ctx, &registry.Health{HTTP: srv.URL + "/down"}, nil); err == nil || !strings.Contains(err.Error(), "503") {
		t.Errorf("503: %v", err)
	}
	if err := Once(ctx, &registry.Health{TCP: srv.Listener.Addr().String()}, nil); err != nil {
		t.Errorf("tcp: %v", err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	l.Close()
	if err := Once(ctx, &registry.Health{TCP: closed}, nil); err == nil {
		t.Error("a closed port must fail")
	}
	fail := func(string) error { return errors.New("exit status 1") }
	if err := Once(ctx, &registry.Health{Cmd: "check"}, fail); err == nil || !strings.Contains(err.Error(), `cmd "check"`) {
		t.Errorf("cmd: %v", err)
	}
	if err := Once(ctx, &registry.Health{}, nil); err == nil {
		t.Error("no check declared must fail")
	}
}

func TestWaitRetriesUntilHealthy(t *testing.T) {
	var calls atomic.Int32
	run := func(string) error {
		if calls.Add(1) < 3 {
			return errors.New("not yet")
		}
		return nil
	}
	if err := Wait(context.Background(), &registry.Health{Cmd: "x"}, run, time.Second, 10*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Errorf("calls = %d", calls.Load())
	}
}

func TestWaitGivesUp(t *testing.T) {
	run := func(string) error { return errors.New("down") }
	start := time.Now()
	err := Wait(context.Background(), &registry.Health{Cmd: "x"}, run, 50*time.Millisecond, 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "down") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > time.Second {
		t.Errorf("waited %s", time.Since(start))
	}
}
