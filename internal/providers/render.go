package providers

import "fmt"

// Render reads services and managed Postgres from the Render API v1.
type Render struct{ Token string }

func (Render) Name() string { return "render" }

func (r Render) List() ([]Resource, error) {
	if r.Token == "" {
		return nil, fmt.Errorf("no token")
	}
	auth := "Bearer " + r.Token
	var out []Resource

	// Services (web, worker, cron, static).
	var services []struct {
		Service struct {
			ID             string `json:"id"`
			Name           string `json:"name"`
			Type           string `json:"type"`
			Region         string `json:"region"`
			Suspended      string `json:"suspended"`
			ServiceDetails struct {
				Plan string `json:"plan"`
			} `json:"serviceDetails"`
		} `json:"service"`
	}
	if err := getJSON("https://api.render.com/v1/services?limit=100", "Authorization", auth, &services); err != nil {
		return nil, err
	}
	for _, s := range services {
		status := "active"
		if s.Service.Suspended == "suspended" {
			status = "suspended"
		}
		out = append(out, Resource{
			Provider: "render",
			ID:       s.Service.ID,
			Name:     s.Service.Name,
			Kind:     s.Service.Type,
			Status:   status,
			Region:   s.Service.Region,
			Size:     s.Service.ServiceDetails.Plan,
		})
	}

	// Managed Postgres.
	var pg []struct {
		Postgres struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
			Region string `json:"region"`
			Plan   string `json:"plan"`
		} `json:"postgres"`
	}
	if err := getJSON("https://api.render.com/v1/postgres?limit=100", "Authorization", auth, &pg); err != nil {
		// Postgres listing is best-effort; a services-only result is still useful.
		return out, nil
	}
	for _, p := range pg {
		out = append(out, Resource{
			Provider: "render",
			ID:       p.Postgres.ID,
			Name:     p.Postgres.Name,
			Kind:     "postgres",
			Status:   p.Postgres.Status,
			Region:   p.Postgres.Region,
			Size:     p.Postgres.Plan,
		})
	}
	return out, nil
}
