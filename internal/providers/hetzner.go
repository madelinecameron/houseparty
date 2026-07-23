package providers

import "fmt"

// Hetzner reads servers from the Hetzner Cloud API.
type Hetzner struct{ Token string }

func (Hetzner) Name() string { return "hetzner" }

func (h Hetzner) List() ([]Resource, error) {
	if h.Token == "" {
		return nil, fmt.Errorf("no token")
	}
	var body struct {
		Servers []struct {
			ID        int    `json:"id"`
			Name      string `json:"name"`
			Status    string `json:"status"`
			PublicNet struct {
				IPv4 struct {
					IP string `json:"ip"`
				} `json:"ipv4"`
			} `json:"public_net"`
			Datacenter struct {
				Location struct {
					Name string `json:"name"`
				} `json:"location"`
			} `json:"datacenter"`
		} `json:"servers"`
	}
	err := getJSON("https://api.hetzner.cloud/v1/servers?per_page=50",
		"Authorization", "Bearer "+h.Token, &body)
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(body.Servers))
	for _, s := range body.Servers {
		out = append(out, Resource{
			Provider: "hetzner",
			ID:       fmt.Sprint(s.ID),
			Name:     s.Name,
			Kind:     "server",
			Status:   s.Status,
			Region:   s.Datacenter.Location.Name,
			IPv4:     s.PublicNet.IPv4.IP,
		})
	}
	return out, nil
}
