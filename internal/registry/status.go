package registry

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Status records whether a registry target is expected to run.
type Status string

const (
	StatusActive    Status = "active"
	StatusSuspended Status = "suspended"
	StatusRetired   Status = "retired"
)

func statusOrDefault(s Status) Status {
	if s == "" {
		return StatusActive
	}
	return s
}

// StatusOrDefault is the service's status, active when none is declared.
func (s *Service) StatusOrDefault() Status { return statusOrDefault(s.Status) }

// StatusOrDefault is the machine's status, active when none is declared.
func (m *Machine) StatusOrDefault() Status { return statusOrDefault(m.Status) }

// MarshalJSON writes a consistent default status alongside the machine.
func (m *Machine) MarshalJSON() ([]byte, error) {
	type plain Machine
	return json.Marshal(struct {
		*plain
		Status Status `json:"status"`
	}{(*plain)(m), m.StatusOrDefault()})
}

// Job is a named scheduled operation. Houseparty records its disposition;
// its scheduler owns execution and the meaning of a missed run.
type Job struct {
	Name         string `yaml:"name" json:"name"`
	Selector     string `yaml:"selector,omitempty" json:"selector,omitempty"`
	Status       Status `yaml:"status,omitempty" json:"status"`
	StatusReason string `yaml:"status_reason,omitempty" json:"status_reason"`
	Until        string `yaml:"until,omitempty" json:"until,omitempty"`
}

// StatusOrDefault is the job's status, active when none is declared.
func (j *Job) StatusOrDefault() Status { return statusOrDefault(j.Status) }

// MarshalJSON writes a consistent default status alongside the job.
func (j *Job) MarshalJSON() ([]byte, error) {
	type plain Job
	return json.Marshal(struct {
		*plain
		Status Status `json:"status"`
	}{(*plain)(j), j.StatusOrDefault()})
}

func validateStatus(add func(string, ...any), where string, status Status, reason, until string) {
	switch status {
	case "", StatusActive:
		if reason != "" {
			add("%s: status_reason applies only to status suspended or retired", where)
		}
	case StatusSuspended, StatusRetired:
		if strings.TrimSpace(reason) == "" {
			add("%s: status %s needs a status_reason", where, status)
		}
	default:
		add("%s: status %q must be active, suspended or retired", where, status)
	}
	if until != "" {
		if status != StatusSuspended {
			add("%s: until applies only to status suspended", where)
		} else if _, err := time.Parse(time.RFC3339, until); err != nil {
			add("%s: until must be an RFC3339 timestamp with a time zone", where)
		}
	}
}

var jobNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
var timerUnitRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._:-]*(/[A-Za-z0-9][A-Za-z0-9@._:-]*)*$`)

func validJobSelector(selector string) bool {
	parts := strings.SplitN(selector, "/", 3)
	if len(parts) != 3 || !nameRe.MatchString(parts[1]) {
		return false
	}
	switch parts[0] {
	case "sched":
		return jobNameRE.MatchString(parts[2])
	case "timer":
		return timerUnitRE.MatchString(parts[2])
	default:
		return false
	}
}

func validateJobs(add func(string, ...any), e *Env) {
	seen := map[string]bool{}
	for i, job := range e.Jobs {
		if job == nil {
			add("jobs[%d]: job required", i)
			continue
		}
		where := fmt.Sprintf("job %q", job.Name)
		if !jobNameRE.MatchString(job.Name) {
			add("%s: name must be lowercase alphanumeric, hyphen or underscore", where)
		}
		if seen[job.Name] {
			add("%s: duplicate job name", where)
		}
		seen[job.Name] = true
		if job.Selector != "" && !validJobSelector(job.Selector) {
			add("%s: selector must be sched/<project>/<job> or timer/<machine>/<unit>", where)
		}
		validateStatus(add, where, job.Status, job.StatusReason, job.Until)
	}
}
