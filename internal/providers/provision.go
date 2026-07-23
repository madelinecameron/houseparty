package providers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
)

// ProvisionOpts describes a box to create.
type ProvisionOpts struct {
	Name       string
	ServerType string   // hetzner: cx22, cpx11, ...
	Location   string   // hetzner: nbg1, fsn1, hel1, ash, ...
	Image      string   // hetzner: ubuntu-24.04
	UserData   string   // cloud-init / bootstrap script
	SSHKeyIDs  []string // provider ssh key ids/names to inject
}

// Provisioned is the result of creating a box.
type Provisioned struct {
	Provider string
	ID       string
	IPv4     string
}

// Provisioner is implemented by providers that can create boxes.
type Provisioner interface {
	Provider
	Provision(ProvisionOpts) (*Provisioned, error)
}

// Provision creates a Hetzner Cloud server whose cloud-init is the bootstrap
// script. The server boots, joins the tailnet with the advertised tags, and
// runs the stack — no manual SSH required.
func (h Hetzner) Provision(o ProvisionOpts) (*Provisioned, error) {
	if h.Token == "" {
		return nil, fmt.Errorf("HETZNER_TOKEN not set")
	}
	if o.ServerType == "" {
		o.ServerType = "cx22"
	}
	if o.Image == "" {
		o.Image = "ubuntu-24.04"
	}
	if o.Location == "" {
		o.Location = "nbg1"
	}
	payload := map[string]any{
		"name":               o.Name,
		"server_type":        o.ServerType,
		"image":              o.Image,
		"location":           o.Location,
		"user_data":          o.UserData,
		"start_after_create": true,
	}
	if len(o.SSHKeyIDs) > 0 {
		payload["ssh_keys"] = o.SSHKeyIDs
	}
	body, _ := json.Marshal(payload)

	req, _ := http.NewRequest("POST", "https://api.hetzner.cloud/v1/servers", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+h.Token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out struct {
		Server struct {
			ID        int `json:"id"`
			PublicNet struct {
				IPv4 struct {
					IP string `json:"ip"`
				} `json:"ipv4"`
			} `json:"public_net"`
		} `json:"server"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := out.Error.Message
		if msg == "" {
			msg = resp.Status
		}
		return nil, fmt.Errorf("hetzner create server: %s", msg)
	}
	return &Provisioned{
		Provider: "hetzner",
		ID:       fmt.Sprint(out.Server.ID),
		IPv4:     out.Server.PublicNet.IPv4.IP,
	}, nil
}
