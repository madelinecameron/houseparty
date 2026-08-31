package providers

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// ProvisionOpts describes a box to create. The fields are provider-agnostic;
// each Provisioner maps them onto its own vocabulary and fills in its own
// defaults when a field is empty (see ProvisionDefaults).
type ProvisionOpts struct {
	Name       string
	ServerType string   // hetzner: cx22, cpx11, ... | vultr: vc2-1c-2gb, ...
	Location   string   // hetzner: nbg1, fsn1, ash, ... | vultr: ewr, ord, fra, ...
	Image      string   // hetzner: ubuntu-24.04 | vultr: ubuntu-24.04 or a numeric os_id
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

// Defaults are a provider's fallbacks for the fields the operator left empty.
// Exposed so the CLI can show what a --dry-run would actually create.
type Defaults struct {
	ServerType string
	Location   string
	Image      string
}

// ProvisionDefaults returns the defaults a provider applies, or false if the
// provider cannot provision at all.
func ProvisionDefaults(name string) (Defaults, bool) {
	switch name {
	case "hetzner":
		return Defaults{ServerType: "cx22", Location: "nbg1", Image: "ubuntu-24.04"}, true
	case "vultr":
		// vc2-1c-2gb, not the $5 1GB plan: the standard-web stack runs Caddy,
		// Postgres and Redis on one box and 1GB leaves nothing for the app.
		return Defaults{ServerType: "vc2-1c-2gb", Location: "ewr", Image: "ubuntu-24.04"}, true
	case "proxmox":
		// Proxmox has no plan catalogue, so the size slug is the specification:
		// two cores and 4GB, which is the same shape as the cloud defaults above
		// and for the same reason. Location is the node and Image is the
		// template; both are resolved from the environment when left empty,
		// because neither has a value that is right on every node.
		return Defaults{ServerType: "2c-4g"}, true
	default:
		return Defaults{}, false
	}
}

func (o *ProvisionOpts) applyDefaults(d Defaults) {
	if o.ServerType == "" {
		o.ServerType = d.ServerType
	}
	if o.Location == "" {
		o.Location = d.Location
	}
	if o.Image == "" {
		o.Image = d.Image
	}
}

// Provision creates a Hetzner Cloud server whose cloud-init is the bootstrap
// script. The server boots, joins the tailnet with the advertised tags, and
// runs the stack — no manual SSH required.
func (h Hetzner) Provision(o ProvisionOpts) (*Provisioned, error) {
	if h.Token == "" {
		return nil, fmt.Errorf("HETZNER_TOKEN not set")
	}
	d, _ := ProvisionDefaults("hetzner")
	o.applyDefaults(d)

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
	status, err := postJSON("https://api.hetzner.cloud/v1/servers",
		"Authorization", "Bearer "+h.Token, payload, &out)
	if err != nil {
		return nil, err
	}
	if !ok2xx(status) {
		return nil, fmt.Errorf("hetzner create server: %s", orStatus(out.Error.Message, status))
	}
	return &Provisioned{
		Provider: "hetzner",
		ID:       fmt.Sprint(out.Server.ID),
		IPv4:     out.Server.PublicNet.IPv4.IP,
	}, nil
}

// Provision creates a Vultr instance whose startup script is the bootstrap, so
// it boots, joins the tailnet with the advertised tags, and runs the stack the
// same way a Hetzner box does. Two Vultr-specific wrinkles are handled here:
// user data must be base64-encoded, and the OS is chosen by numeric id rather
// than a slug, so a human image name is resolved against /v2/os first.
func (v Vultr) Provision(o ProvisionOpts) (*Provisioned, error) {
	if v.Token == "" {
		return nil, fmt.Errorf("VULTR_API_KEY not set")
	}
	d, _ := ProvisionDefaults("vultr")
	o.applyDefaults(d)

	osID, err := v.osID(o.Image)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{
		"region":      o.Location,
		"plan":        o.ServerType,
		"os_id":       osID,
		"label":       o.Name,
		"hostname":    o.Name,
		"user_data":   base64.StdEncoding.EncodeToString([]byte(o.UserData)),
		"backups":     "disabled",
		"enable_ipv6": false,
	}
	if len(o.SSHKeyIDs) > 0 {
		payload["sshkey_id"] = o.SSHKeyIDs
	}

	var out struct {
		Instance struct {
			ID     string `json:"id"`
			MainIP string `json:"main_ip"`
		} `json:"instance"`
		Error string `json:"error"`
	}
	status, err := postJSON(vultrAPI+"/instances",
		"Authorization", "Bearer "+v.Token, payload, &out)
	if err != nil {
		return nil, err
	}
	if !ok2xx(status) {
		return nil, fmt.Errorf("vultr create instance: %s", orStatus(out.Error, status))
	}
	ip := out.Instance.MainIP
	if ip == "0.0.0.0" {
		// Vultr reports the placeholder address until the IP is assigned a moment
		// later; report it as unknown rather than as a real address.
		ip = ""
	}
	return &Provisioned{Provider: "vultr", ID: out.Instance.ID, IPv4: ip}, nil
}

// osID maps an image slug like "ubuntu-24.04" to Vultr's numeric os_id. An
// image that is already numeric is passed straight through, so an operator can
// always name an exact id instead of relying on the matching below.
func (v Vultr) osID(image string) (int, error) {
	if n, err := strconv.Atoi(image); err == nil {
		return n, nil
	}
	var body struct {
		OS []struct {
			ID     int    `json:"id"`
			Name   string `json:"name"`
			Arch   string `json:"arch"`
			Family string `json:"family"`
		} `json:"os"`
	}
	if err := getJSON(vultrAPI+"/os?per_page=500",
		"Authorization", "Bearer "+v.Token, &body); err != nil {
		return 0, fmt.Errorf("vultr: list images: %w", err)
	}
	// "ubuntu-24.04" -> family "ubuntu" plus a version that must appear in the
	// display name ("Ubuntu 24.04 LTS x64").
	family, version, _ := strings.Cut(strings.ToLower(image), "-")
	for _, o := range body.OS {
		if !strings.EqualFold(o.Family, family) || o.Arch != "x64" {
			continue
		}
		if version == "" || strings.Contains(o.Name, version) {
			return o.ID, nil
		}
	}
	return 0, fmt.Errorf("vultr: no x64 image matching %q — pass --image with a numeric Vultr os_id to be explicit", image)
}

func orStatus(msg string, status int) string {
	if msg != "" {
		return msg
	}
	if t := http.StatusText(status); t != "" {
		return fmt.Sprintf("%d %s", status, t)
	}
	return fmt.Sprintf("HTTP %d", status)
}
