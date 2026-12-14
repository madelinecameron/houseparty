package registry

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestManifestPublishesHoldsWithoutExpiringThem(t *testing.T) {
	reg, err := loadMachines(t, map[string]string{"acme/prod.yaml": `
project: acme
env: prod
machines:
  - name: fixture-worker
    class: internal
    provider: physical
    status: suspended
    status_reason: Replace test hardware
    until: 2030-01-07T08:00:00Z
services:
  - name: fixture-api
    connect: provider-api
    machine: fixture-worker
    status: suspended
    status_reason: Inspect test dependency
    until: "2030-01-07T09:30:00-05:00"
jobs:
  - name: collect_reports
    selector: sched/acme/collect_reports
    status: suspended
    status_reason: Waiting for test provider
    until: 2030-01-07T10:00:00Z
  - name: sample_job
`})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(reg.Envs[0])
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Machines []Machine
		Services []Service
		Jobs     []Job
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Jobs) != 2 || got.Jobs[0].Name != "collect_reports" || got.Jobs[0].Status != StatusSuspended ||
		got.Jobs[0].Selector != "sched/acme/collect_reports" ||
		got.Jobs[0].Until != "2030-01-07T10:00:00Z" || got.Jobs[1].Status != StatusActive ||
		got.Machines[0].Status != StatusSuspended || got.Machines[0].Until != "2030-01-07T08:00:00Z" ||
		got.Services[0].Status != StatusSuspended || got.Services[0].Until != "2030-01-07T09:30:00-05:00" {
		t.Errorf("inventory lost a hold: %s", data)
	}
}

func TestHeldJobValidation(t *testing.T) {
	tests := []struct {
		name string
		jobs []*Job
		want string
	}{
		{"active deadline", []*Job{{Name: "collect_reports", Until: "2030-01-07T10:00:00Z"}}, "until applies only"},
		{"missing reason", []*Job{{Name: "collect_reports", Status: StatusSuspended}}, "needs a status_reason"},
		{"date only", []*Job{{Name: "collect_reports", Status: StatusSuspended, StatusReason: "Fixture", Until: "2030-01-07"}}, "must be an RFC3339"},
		{"duplicate", []*Job{{Name: "collect_reports"}, {Name: "collect_reports"}}, "duplicate job name"},
		{"missing job", []*Job{nil}, "job required"},
		{"partial selector", []*Job{{Name: "collect_reports", Selector: "collect_reports"}}, "selector must be"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := Env{Project: "acme", Env: "prod", Jobs: test.jobs}
			if err := env.Validate(); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err = %v, want %q", err, test.want)
			}
		})
	}
}

func TestJobsCannotShareSelectorAcrossEnvironments(t *testing.T) {
	_, err := loadMachines(t, map[string]string{
		"fixture/prod.yaml": "project: fixture\nenv: prod\njobs:\n  - {name: first, selector: timer/fixture-worker/example/check}\n",
		"fixture/dev.yaml":  "project: fixture\nenv: dev\njobs:\n  - {name: second, selector: timer/fixture-worker/example/check}\n",
	})
	if err == nil || !strings.Contains(err.Error(), "job selector") {
		t.Fatalf("duplicate selector = %v", err)
	}
}

func TestJobsOnlyManifest(t *testing.T) {
	reg, err := loadMachines(t, map[string]string{"acme/prod.yaml": `
project: acme
env: prod
jobs:
  - name: collect_reports
`})
	if err != nil || len(reg.Envs) != 1 || len(reg.Envs[0].Jobs) != 1 {
		t.Fatalf("registry = %+v, %v", reg, err)
	}
}
