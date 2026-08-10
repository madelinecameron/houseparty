package providers

import "fmt"

// vultrAPI is the API v2 base URL. It is a var so tests can point the client at
// a local server without a live account.
var vultrAPI = "https://api.vultr.com/v2"

// Vultr reads instances from the Vultr API v2.
type Vultr struct{ Token string }

func (Vultr) Name() string { return "vultr" }

func (v Vultr) List() ([]Resource, error) {
	if v.Token == "" {
		return nil, fmt.Errorf("no token")
	}
	var body struct {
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
	err := getJSON(vultrAPI+"/instances?per_page=100",
		"Authorization", "Bearer "+v.Token, &body)
	if err != nil {
		return nil, err
	}
	pools := v.nodePoolsByNode()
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
			Pool:     pools[name],
		})
	}
	return out, nil
}

// nodePoolsByNode maps each VKE worker node's label to its node pool label, so
// List can tell which service a "<pool>-<suffix>" instance was provisioned for.
// The join key is the node label, which is identical to the instance label
// Vultr reports in /v2/instances. Failure to read clusters (no VKE access or no
// clusters) is not fatal: enrichment is best-effort and returns an empty map.
func (v Vultr) nodePoolsByNode() map[string]string {
	var body struct {
		Clusters []struct {
			NodePools []struct {
				Label string `json:"label"`
				Nodes []struct {
					Label string `json:"label"`
				} `json:"nodes"`
			} `json:"node_pools"`
		} `json:"vke_clusters"`
	}
	if err := getJSON(vultrAPI+"/kubernetes/clusters?per_page=100",
		"Authorization", "Bearer "+v.Token, &body); err != nil {
		return nil
	}
	pools := make(map[string]string)
	for _, c := range body.Clusters {
		for _, np := range c.NodePools {
			for _, n := range np.Nodes {
				pools[n.Label] = np.Label
			}
		}
	}
	return pools
}
