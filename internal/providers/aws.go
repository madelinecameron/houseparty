package providers

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// AWS reads EC2 and RDS inventory by shelling out to the `aws` CLI.
//
// Every other provider here is a direct HTTP call, but AWS signs requests with
// SigV4 and resolves credentials through a chain that includes SSO, MFA,
// assumed roles and profile files. Reimplementing that means either hand-rolling
// security-sensitive crypto or taking on aws-sdk-go-v2, which would multiply a
// dependency list that is currently one item. The CLI already does all of it,
// and shelling out to the real tool is the stance the rest of houseparty takes
// with tailscale, ssh, psql, kamal and op.
//
// It is also the only provider that is multi-account and multi-region, so a
// sweep is a profile x region matrix rather than one call.
type AWS struct {
	Profile string
	Region  string
}

func (a AWS) Name() string { return "aws" }

// awsRunner is overridable in tests.
var awsRunner = func(args ...string) ([]byte, error) {
	cmd := exec.Command("aws", args...)
	// A credential chain that decides to prompt (expired SSO, MFA) would
	// otherwise hang a status sweep indefinitely.
	cmd.Env = append(os.Environ(), "AWS_PAGER=")
	done := make(chan struct{})
	var out []byte
	var err error
	go func() {
		out, err = cmd.Output()
		close(done)
	}()
	select {
	case <-done:
		return out, err
	case <-time.After(45 * time.Second):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return nil, fmt.Errorf("`aws %s` timed out — an expired SSO session prompts and then hangs; try `aws sso login`", strings.Join(args[:2], " "))
	}
}

// awsAvailable reports whether the CLI is installed.
func awsAvailable() bool {
	_, err := exec.LookPath("aws")
	return err == nil
}

func (a AWS) List() ([]Resource, error) {
	var out []Resource

	ec2, err := a.ec2()
	if err != nil {
		return nil, err
	}
	out = append(out, ec2...)

	// RDS is best-effort: an account with no RDS permission should still report
	// its EC2 fleet rather than nothing.
	if rds, err := a.rds(); err == nil {
		out = append(out, rds...)
	}
	return out, nil
}

type awsInstances struct {
	Reservations []struct {
		Instances []struct {
			InstanceID       string `json:"InstanceId"`
			InstanceType     string `json:"InstanceType"`
			PublicIPAddress  string `json:"PublicIpAddress"`
			PrivateIPAddress string `json:"PrivateIpAddress"`
			State            struct {
				Name string `json:"Name"`
			} `json:"State"`
			Placement struct {
				AvailabilityZone string `json:"AvailabilityZone"`
			} `json:"Placement"`
			Tags []struct {
				Key   string `json:"Key"`
				Value string `json:"Value"`
			} `json:"Tags"`
		} `json:"Instances"`
	} `json:"Reservations"`
}

func (a AWS) ec2() ([]Resource, error) {
	raw, err := awsRunner("ec2", "describe-instances",
		"--profile", a.Profile, "--region", a.Region, "--output", "json")
	if err != nil {
		return nil, fmt.Errorf("ec2 describe-instances (%s/%s): %w", a.Profile, a.Region, err)
	}
	var body awsInstances
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("ec2 describe-instances (%s/%s): %w", a.Profile, a.Region, err)
	}
	return body.resources(a.Region), nil
}

func (body awsInstances) resources(region string) []Resource {
	var out []Resource
	for _, r := range body.Reservations {
		for _, in := range r.Instances {
			// Terminated instances linger in the API for an hour; reporting
			// them would resurrect resources that are already gone.
			if in.State.Name == "terminated" || in.State.Name == "shutting-down" {
				continue
			}
			// EC2 has no name field — the console shows the "Name" tag, so a
			// listing keyed on anything else is unrecognizable to a human.
			name := ""
			for _, t := range in.Tags {
				if t.Key == "Name" {
					name = t.Value
					break
				}
			}
			if name == "" {
				name = in.InstanceID
			}
			ip := in.PublicIPAddress
			if ip == "" {
				ip = in.PrivateIPAddress
			}
			out = append(out, Resource{
				Provider: "aws",
				ID:       in.InstanceID,
				Name:     name,
				Kind:     "server",
				Status:   in.State.Name,
				Region:   region,
				IPv4:     ip,
				Size:     in.InstanceType,
			})
		}
	}
	return out
}

type awsDatabases struct {
	DBInstances []struct {
		Identifier string `json:"DBInstanceIdentifier"`
		Class      string `json:"DBInstanceClass"`
		Engine     string `json:"Engine"`
		Status     string `json:"DBInstanceStatus"`
		Region     string `json:"AvailabilityZone"`
		Endpoint   struct {
			Address string `json:"Address"`
		} `json:"Endpoint"`
	} `json:"DBInstances"`
}

func (a AWS) rds() ([]Resource, error) {
	raw, err := awsRunner("rds", "describe-db-instances",
		"--profile", a.Profile, "--region", a.Region, "--output", "json")
	if err != nil {
		return nil, fmt.Errorf("rds describe-db-instances (%s/%s): %w", a.Profile, a.Region, err)
	}
	var body awsDatabases
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("rds describe-db-instances (%s/%s): %w", a.Profile, a.Region, err)
	}
	return body.resources(a.Region), nil
}

func (body awsDatabases) resources(region string) []Resource {
	out := make([]Resource, 0, len(body.DBInstances))
	for _, db := range body.DBInstances {
		out = append(out, Resource{
			Provider: "aws",
			// The identifier, not DbiResourceId: it is what the console shows
			// and what anyone would put in a manifest.
			ID:     db.Identifier,
			Name:   db.Identifier,
			Kind:   awsEngineKind(db.Engine),
			Status: db.Status,
			Region: region,
			IPv4:   db.Endpoint.Address,
			Size:   db.Class,
		})
	}
	return out
}

// awsEngineKind maps an RDS engine to a houseparty role-ish kind, so
// kindToRole files a Postgres instance as postgres rather than "other".
func awsEngineKind(engine string) string {
	e := strings.ToLower(engine)
	switch {
	case strings.HasPrefix(e, "aurora-postgresql"), strings.HasPrefix(e, "postgres"):
		return "postgres"
	case strings.HasPrefix(e, "aurora-mysql"), strings.HasPrefix(e, "mysql"), strings.HasPrefix(e, "mariadb"):
		return "mysql"
	default:
		return e
	}
}

// awsDetected builds one provider per profile x region.
//
// Unlike the token-based providers, AWS credentials are usually already present
// on a developer machine, so activating whenever the CLI exists would make every
// houseparty run reach into whatever account happened to be configured. It is
// opt-in instead: no HOUSEPARTY_AWS_PROFILES, no AWS sweep.
func awsDetected() (active []Provider, skipped []string) {
	profiles := splitList(os.Getenv("HOUSEPARTY_AWS_PROFILES"))
	if len(profiles) == 0 {
		return nil, []string{"aws (set HOUSEPARTY_AWS_PROFILES)"}
	}
	if !awsAvailable() {
		return nil, []string{"aws (aws CLI not installed)"}
	}
	regions := splitList(os.Getenv("HOUSEPARTY_AWS_REGIONS"))
	if len(regions) == 0 {
		return nil, []string{"aws (set HOUSEPARTY_AWS_REGIONS)"}
	}
	for _, p := range profiles {
		for _, r := range regions {
			active = append(active, &AWS{Profile: p, Region: r})
		}
	}
	return active, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
