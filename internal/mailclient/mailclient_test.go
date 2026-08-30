package mailclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSendUsesWorkplaceProtocolsCallerHeader(t *testing.T) {
	requestCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		if got := r.Header.Get("X-Workplace-Protocols-Agent"); got != "agent:example" {
			t.Errorf("X-Workplace-Protocols-Agent = %q, want agent:example", got)
		}
		if got := r.Header.Get("X-Fabric-Agent"); got != "" {
			t.Errorf("retired caller header was sent: %q", got)
		}

		switch requestCount {
		case 1:
			w.Header().Set("Mcp-Session-Id", "session-example")
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
		case 2:
			w.WriteHeader(http.StatusNoContent)
		case 3:
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"sent"}]}}`)
		default:
			t.Errorf("unexpected request %d", requestCount)
		}
	}))
	defer server.Close()

	reply, err := New(server.URL, "agent:example").Send(
		context.Background(),
		[]string{"human:operator"},
		"DIGEST",
		map[string]string{"subject": "Fleet brief"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if reply != "sent" {
		t.Fatalf("reply = %q, want sent", reply)
	}
	if requestCount != 3 {
		t.Fatalf("request count = %d, want 3", requestCount)
	}
}
