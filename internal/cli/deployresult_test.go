package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/ui"
)

func TestNotifyIncludesMailboxReceiptOnlyWhenPresent(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	for _, test := range []struct{ receipt, suffix string }{{id, " message_id=" + id}, {"", ""}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"message_id":%q}`, test.receipt)
		}))
		defer server.Close()
		t.Setenv("MAILBOX_URL", server.URL)
		t.Setenv("MAILBOX_TOKEN", "fixture")
		var output strings.Builder
		ctx := &Context{Cfg: &config.Config{}, Err: &output}
		ctx.SendDeployResult = ctx.sendDeployResult
		ctx.notify([]string{"agent:author"}, DeployResult{Result: "passed", Service: "proj/prod/job"})

		if want := ui.Info("sent DEPLOY_RESULT (passed) for proj/prod/job to agent:author"+test.suffix) + "\n"; output.String() != want {
			t.Errorf("got %q, want %q", output.String(), want)
		}
	}
}
