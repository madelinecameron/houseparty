package providers

import (
	"fmt"
	"strconv"
)

// Hetzner reads servers from the Hetzner Cloud API.
type Hetzner struct{ Token string }

func (Hetzner) Name() string { return "hetzner" }

// parsePrice reads a Hetzner price string ("4.5100000000") as a float, treating
// an unparseable value as unknown (0) rather than failing the whole listing.
// Hetzner quotes in EUR; the small rounding error versus USD is acceptable for
// an at-a-glance estimate and is noted in the cost output.
func parsePrice(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return f
}

// hetznerServers is the shape of Hetzner's /v1/servers payload, named so the
// Clawband transport can decode the same passthrough payload and share
// resources() below.
type hetznerServers struct {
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
		ServerType struct {
			Name   string `json:"name"`
			Prices []struct {
				Location     string `json:"location"`
				PriceMonthly struct {
					Gross string `json:"gross"`
				} `json:"price_monthly"`
			} `json:"prices"`
		} `json:"server_type"`
	} `json:"servers"`
}

func (h Hetzner) List() ([]Resource, error) {
	if h.Token == "" {
		return nil, fmt.Errorf("no token")
	}
	var body hetznerServers
	err := getJSON("https://api.hetzner.cloud/v1/servers?per_page=50",
		"Authorization", "Bearer "+h.Token, &body)
	if err != nil {
		return nil, err
	}
	return body.resources(), nil
}

func (body hetznerServers) resources() []Resource {
	out := make([]Resource, 0, len(body.Servers))
	for _, s := range body.Servers {
		loc := s.Datacenter.Location.Name
		var monthly float64
		for _, p := range s.ServerType.Prices {
			if p.Location == loc {
				monthly = parsePrice(p.PriceMonthly.Gross)
				break
			}
		}
		out = append(out, Resource{
			Provider:   "hetzner",
			ID:         fmt.Sprint(s.ID),
			Name:       s.Name,
			Kind:       "server",
			Status:     s.Status,
			Region:     loc,
			IPv4:       s.PublicNet.IPv4.IP,
			Size:       s.ServerType.Name,
			MonthlyUSD: monthly,
		})
	}
	return out
}
