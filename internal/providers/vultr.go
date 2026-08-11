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

func (v Vultr) List() ([]Resource, error) {
	if v.Token == "" {
		return nil, fmt.Errorf("no token")
	}
	var body vultrInstances
	err := getJSON("https://api.vultr.com/v2/instances?per_page=100",
		"Authorization", "Bearer "+v.Token, &body)
	if err != nil {
		return nil, err
	}
	return body.resources(), nil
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
