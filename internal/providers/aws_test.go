package providers

import (
	"fmt"
	"strings"
	"testing"
)

// stubAWS replaces the CLI with canned output, keyed on the first two args
// ("ec2 describe-instances"). Returns a restore func.
func stubAWS(t *testing.T, out map[string]string, fail map[string]error) func() {
	t.Helper()
	prev := awsRunner
	awsRunner = func(args ...string) ([]byte, error) {
		key := strings.Join(args[:2], " ")
		if err, bad := fail[key]; bad {
			return nil, err
		}
		body, ok := out[key]
		if !ok {
			return nil, fmt.Errorf("unexpected call: %v", args)
		}
		return []byte(body), nil
	}
	return func() { awsRunner = prev }
}

// Example EC2 and RDS responses.
const awsEC2JSON = `{"Reservations":[{"Instances":[
	{"InstanceId":"i-00000000000000001","InstanceType":"t4g.nano","State":{"Name":"running"},
	 "PrivateIpAddress":"192.0.2.71","Placement":{"AvailabilityZone":"us-east-1a"},
	 "Tags":[{"Key":"ManagedBy","Value":"terraform"},{"Key":"Name","Value":"globex-bastion"},
	         {"Key":"Project","Value":"globex"}]}
]}]}`

const awsRDSJSON = `{"DBInstances":[
	{"DBInstanceIdentifier":"acme-postgres","DBInstanceClass":"db.t4g.micro","Engine":"postgres",
	 "DBInstanceStatus":"available","AvailabilityZone":"us-east-1a",
	 "Endpoint":{"Address":"acme-postgres.example.net"}},
	{"DBInstanceIdentifier":"globex-postgres","DBInstanceClass":"db.t4g.micro","Engine":"postgres",
	 "DBInstanceStatus":"available","AvailabilityZone":"us-east-1a","Endpoint":{"Address":"x"}}
]}`

func TestAWSListsEC2AndRDS(t *testing.T) {
	defer stubAWS(t, map[string]string{
		"ec2 describe-instances":    awsEC2JSON,
		"rds describe-db-instances": awsRDSJSON,
	}, nil)()

	got, err := AWS{Profile: "acme", Region: "us-east-1"}.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("want 1 ec2 + 2 rds, got %d: %+v", len(got), got)
	}

	ec2 := got[0]
	// EC2 has no name field; the console shows the "Name" tag, so a listing
	// keyed on anything else is unrecognizable to a human.
	if ec2.Name != "globex-bastion" {
		t.Errorf("Name tag not used: %q", ec2.Name)
	}
	if ec2.ID != "i-00000000000000001" || ec2.Kind != "server" || ec2.Size != "t4g.nano" {
		t.Errorf("ec2 mismapped: %+v", ec2)
	}
	// No public IP on this box, so the private one is reported rather than "".
	if ec2.IPv4 != "192.0.2.71" {
		t.Errorf("ip = %q, want the private address as fallback", ec2.IPv4)
	}
	if ec2.Region != "us-east-1" {
		t.Errorf("region = %q", ec2.Region)
	}

	db := got[1]
	// The identifier, not DbiResourceId — it is what the console shows and what
	// anyone would put in a manifest as provider_id.
	if db.ID != "acme-postgres" || db.Kind != "postgres" || db.Size != "db.t4g.micro" {
		t.Errorf("rds mismapped: %+v", db)
	}
}

// Terminated instances linger in the API for about an hour. Reporting them
// would resurrect resources that are already gone, and `status` would then
// insist a deleted box still exists.
func TestAWSSkipsTerminatedInstances(t *testing.T) {
	defer stubAWS(t, map[string]string{
		"ec2 describe-instances": `{"Reservations":[{"Instances":[
			{"InstanceId":"i-live","InstanceType":"t3.micro","State":{"Name":"running"}},
			{"InstanceId":"i-dead","InstanceType":"t3.micro","State":{"Name":"terminated"}},
			{"InstanceId":"i-going","InstanceType":"t3.micro","State":{"Name":"shutting-down"}}
		]}]}`,
		"rds describe-db-instances": `{"DBInstances":[]}`,
	}, nil)()

	got, _ := AWS{Profile: "p", Region: "us-east-1"}.List()
	if len(got) != 1 || got[0].ID != "i-live" {
		t.Fatalf("only the running instance should be reported: %+v", got)
	}
}

// An account whose key cannot read RDS should still report its EC2 fleet.
// Failing the whole provider would make reconcile treat every AWS service as
// unknown, which is a much bigger loss than missing the databases.
func TestAWSRDSFailureStillReportsEC2(t *testing.T) {
	defer stubAWS(t,
		map[string]string{"ec2 describe-instances": awsEC2JSON},
		map[string]error{"rds describe-db-instances": fmt.Errorf("AccessDenied")},
	)()

	got, err := AWS{Profile: "p", Region: "us-east-1"}.List()
	if err != nil {
		t.Fatalf("RDS failure must not fail the provider: %v", err)
	}
	if len(got) != 1 || got[0].Name != "globex-bastion" {
		t.Fatalf("ec2 should survive: %+v", got)
	}
}

// EC2 failing is different: with no inventory at all, returning nil would let
// reconcile read the account as empty and report every AWS service as deleted.
func TestAWSEC2FailureIsAnError(t *testing.T) {
	defer stubAWS(t, nil, map[string]error{
		"ec2 describe-instances": fmt.Errorf("ExpiredToken"),
	})()

	if _, err := (AWS{Profile: "p", Region: "us-east-1"}).List(); err == nil {
		t.Fatal("a failed EC2 listing must surface, not read as an empty account")
	}
}

func TestAWSEngineKind(t *testing.T) {
	for engine, want := range map[string]string{
		"postgres":          "postgres",
		"aurora-postgresql": "postgres",
		"mysql":             "mysql",
		"mariadb":           "mysql",
		"aurora-mysql":      "mysql",
		"sqlserver-ex":      "sqlserver-ex",
	} {
		if got := awsEngineKind(engine); got != want {
			t.Errorf("awsEngineKind(%q) = %q, want %q", engine, got, want)
		}
	}
}

// AWS credentials are usually already on a developer machine, so activating
// whenever the CLI exists would make every run reach into whatever account
// happened to be configured. It is opt-in.
func TestAWSIsOptIn(t *testing.T) {
	t.Setenv("HOUSEPARTY_AWS_PROFILES", "")
	t.Setenv("HOUSEPARTY_AWS_REGIONS", "")
	active, skipped := awsDetected()
	if len(active) != 0 {
		t.Error("AWS must not activate without explicit configuration")
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], "HOUSEPARTY_AWS_PROFILES") {
		t.Errorf("skip reason should name the variable: %v", skipped)
	}
}

// The sweep is a profile x region matrix, so the config stays a list even when
// only one of each is set today.
func TestAWSDetectsProfileRegionMatrix(t *testing.T) {
	if !awsAvailable() {
		t.Skip("aws CLI not installed")
	}
	t.Setenv("HOUSEPARTY_AWS_PROFILES", "acme, globex")
	t.Setenv("HOUSEPARTY_AWS_REGIONS", "us-east-1,us-west-2")
	active, _ := awsDetected()
	if len(active) != 4 {
		t.Fatalf("2 profiles x 2 regions = 4 providers, got %d", len(active))
	}
	for _, p := range active {
		if p.Name() != "aws" {
			t.Errorf("name = %q", p.Name())
		}
	}
}
