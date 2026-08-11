package providers

import "fmt"

// Vultr reads instances from the Vultr API v2.
type Vultr struct{ Token string }

func (Vultr) Name() string { return "vultr" }

// vultrInstances is the shape of Vultr's /v2/instances payload. It is a named
// type because the Clawband connector passes this same payload through
// verbatim, so both transports decode into it and share resources() below.
type vultrInstances struct {
	Instances []struct {
		ID       string `json:"id"`
		Label    string `json:"label"`
		Hostname string `json:"hostname"`
		Status   string `json:"status"`
		Region   string `json:"region"`
		MainIP   string `json:"main_ip"`
		Plan     string `json:"plan"`
	} `json:"instances"`
}

// vultrClusters is the shape of Vultr's /v2/kubernetes/clusters payload, shared
// with the Clawband transport.
type vultrClusters struct {
	Clusters []struct {
		ID        string `json:"id"`
		Label     string `json:"label"`
		Region    string `json:"region"`
		Status    string `json:"status"`
		NodePools []struct {
			Plan  string `json:"plan"`
			Nodes []struct {
				ID string `json:"id"`
			} `json:"nodes"`
		} `json:"node_pools"`
	} `json:"vke_clusters"`
}

func (v Vultr) List() ([]Resource, error) {
	if v.Token == "" {
		return nil, fmt.Errorf("no token")
	}
	auth := "Bearer " + v.Token
	var instances vultrInstances
	if err := getJSON("https://api.vultr.com/v2/instances?per_page=100", "Authorization", auth, &instances); err != nil {
		return nil, err
	}
	// Kubernetes awareness is best-effort: without it the node instances are
	// still reported, just as unattributed servers.
	var clusters vultrClusters
	if err := getJSON("https://api.vultr.com/v2/kubernetes/clusters", "Authorization", auth, &clusters); err != nil {
		return instances.resources(), nil
	}
	return vultrResources(instances, clusters), nil
}

// vultrResources folds Kubernetes nodes into the clusters that own them.
//
// VKE node instances are named <pool-label>-<hash> by the control plane, so a
// pool labelled "default" produces machines called "default-000000000001" that
// match no manifest and read as expensive orphans — which is exactly how a
// production cluster first appeared here. They are also the wrong unit to track:
// nodes are replaced on upgrade, scaling and repair, so their ids and names are
// ephemeral while the cluster's are stable.
//
// So the cluster is reported as one resource, priced as its node count, and the
// member instances are dropped from the listing. Registering a cluster means one
// manifest entry keyed on the cluster id, which survives node recycling.
func vultrResources(instances vultrInstances, clusters vultrClusters) []Resource {
	member := map[string]bool{}
	var out []Resource

	for _, c := range clusters.Clusters {
		nodes := 0
		plans := map[string]bool{}
		for _, p := range c.NodePools {
			for _, n := range p.Nodes {
				member[n.ID] = true
				nodes++
			}
			if len(p.Nodes) > 0 {
				plans[p.Plan] = true
			}
		}
		// One plan across the cluster prices exactly. Mixed plans cannot be
		// expressed as N-of-one-size, so the size is left empty and cost
		// reports it as unpriced rather than inventing a number.
		size := ""
		if len(plans) == 1 {
			for p := range plans {
				size = p
			}
		}
		out = append(out, Resource{
			Provider: "vultr",
			ID:       c.ID,
			Name:     c.Label,
			Kind:     "kubernetes",
			Status:   c.Status,
			Region:   c.Region,
			Size:     size,
			Units:    nodes,
		})
	}

	for _, r := range instances.resources() {
		if member[r.ID] {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (body vultrInstances) resources() []Resource {
	out := make([]Resource, 0, len(body.Instances))
	for _, in := range body.Instances {
		name := in.Label
		if name == "" {
			name = in.Hostname
		}
		out = append(out, Resource{
			Provider: "vultr",
			ID:       in.ID,
			Name:     name,
			Kind:     "server",
			Status:   in.Status,
			Region:   in.Region,
			IPv4:     in.MainIP,
			Size:     in.Plan,
		})
	}
	return out
}
