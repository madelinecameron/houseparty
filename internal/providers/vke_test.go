package providers

import (
	"encoding/json"
	"testing"
)

// VKE names its node instances <pool-label>-<hash>, so a pool labelled
// "default" produces machines like "default-000000000001" that match no
// manifest and appear as untracked resources. Node IDs change on upgrade,
// scaling and repair, while cluster IDs are stable.
func TestVultrFoldsKubernetesNodesIntoTheirCluster(t *testing.T) {
	// Node IDs match instance IDs exactly.
	const instancesJSON = `{"instances":[
		{"id":"00000000-0000-4000-8000-000000000001","label":"default-000000000001","status":"active","region":"ewr","main_ip":"203.0.113.21","plan":"vc2-4c-8gb"},
		{"id":"00000000-0000-4000-8000-000000000002","label":"default-000000000002","status":"active","region":"ewr","main_ip":"203.0.113.22","plan":"vc2-4c-8gb"},
		{"id":"00000000-0000-4000-8000-000000000003","label":"acme-internal-api","status":"active","region":"ewr","main_ip":"203.0.113.23","plan":"vc2-2c-4gb"}
	]}`
	const clustersJSON = `{"vke_clusters":[
		{"id":"00000000-0000-4000-8000-000000000004","label":"acme-prod-cluster","region":"ewr","status":"active",
		 "node_pools":[{"plan":"vc2-4c-8gb","nodes":[
			{"id":"00000000-0000-4000-8000-000000000001"},
			{"id":"00000000-0000-4000-8000-000000000002"}]}]}
	]}`

	var inst vultrInstances
	var cl vultrClusters
	if err := json.Unmarshal([]byte(instancesJSON), &inst); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(clustersJSON), &cl); err != nil {
		t.Fatal(err)
	}
	got := vultrResources(inst, cl)

	if len(got) != 2 {
		t.Fatalf("want cluster + the one standalone box, got %d: %+v", len(got), got)
	}
	cluster := got[0]
	if cluster.ID != "00000000-0000-4000-8000-000000000004" || cluster.Name != "acme-prod-cluster" {
		t.Errorf("cluster identity wrong: %+v", cluster)
	}
	if cluster.Kind != "kubernetes" {
		t.Errorf("kind = %q, want kubernetes", cluster.Kind)
	}
	// Priced as its node count, not as one machine.
	if cluster.Units != 2 || cluster.Size != "vc2-4c-8gb" {
		t.Errorf("units/size = %d/%q, want 2/vc2-4c-8gb", cluster.Units, cluster.Size)
	}
	// The member nodes must not also appear, or they read as orphans.
	for _, r := range got {
		if r.Name == "default-000000000001" || r.Name == "default-000000000002" {
			t.Errorf("member node still listed separately: %+v", r)
		}
	}
	// Non-member instances are untouched.
	if got[1].Name != "acme-internal-api" {
		t.Errorf("standalone instance lost: %+v", got[1])
	}
}

// Without the clusters capability (or on a fetch failure) nodes are still
// reported — unattributed, but never invisible.
func TestVultrWithoutClusterDataStillListsNodes(t *testing.T) {
	var inst vultrInstances
	json.Unmarshal([]byte(`{"instances":[{"id":"n1","label":"default-abc","status":"active","plan":"vc2-4c-8gb"}]}`), &inst)
	got := vultrResources(inst, vultrClusters{})
	if len(got) != 1 || got[0].Name != "default-abc" {
		t.Fatalf("node should still be listed: %+v", got)
	}
}

// Mixed plans cannot be expressed as N-of-one-size, so the size is left empty
// and cost reports it unpriced rather than inventing a number.
func TestVultrMixedPlanClusterIsUnpriced(t *testing.T) {
	var cl vultrClusters
	json.Unmarshal([]byte(`{"vke_clusters":[{"id":"c1","label":"mixed","node_pools":[
		{"plan":"vc2-4c-8gb","nodes":[{"id":"a"}]},
		{"plan":"vc2-2c-4gb","nodes":[{"id":"b"}]}]}]}`), &cl)
	got := vultrResources(vultrInstances{}, cl)
	if len(got) != 1 || got[0].Size != "" || got[0].Units != 2 {
		t.Fatalf("mixed-plan cluster: %+v", got)
	}
}
