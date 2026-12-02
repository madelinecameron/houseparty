// Package config resolves houseparty's own settings: where the registry lives,
// the tailnet name, and provider credential sources. Precedence is flags >
// environment > config file > built-in defaults.
package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/madelinecameron/houseparty/internal/notify"
	"gopkg.in/yaml.v3"
)

// Config is the resolved runtime configuration.
type Config struct {
	// RegistryPath is the directory holding env manifests.
	RegistryPath string `yaml:"registry_path"`
	// Tailnet is the MagicDNS suffix, e.g. "tail1234.ts.net". Used to expand
	// short hostnames to FQDNs when needed.
	Tailnet string `yaml:"tailnet,omitempty"`
	// StackDir holds override stack templates; empty falls back to ./stacks.
	StackDir string `yaml:"stack_dir,omitempty"`
	// WorkplaceProtocolsPath is the workplace-protocols.yaml holding tailnet-level facts and the
	// toolchain contract. Empty resolves to a default alongside the registry
	// or in ~/.houseparty.
	WorkplaceProtocolsPath string `yaml:"workplace_protocols_path,omitempty"`
	// DefaultSSHUser is used when a service does not specify one.
	DefaultSSHUser string `yaml:"default_ssh_user,omitempty"`
	// Environments names the segments that mark where a project name ends in a
	// provider resource name, so `import` can split example-acme-prod-web
	// into the project "example-acme". Empty falls back to
	// DefaultEnvironments; set it to adopt an env name this fleet uses that the
	// default list does not know about.
	Environments []string `yaml:"environments,omitempty"`
	// Providers holds where to read each provider's credentials from. Values are
	// env-var names (default) so tokens never live in the config file.
	Providers ProviderCreds `yaml:"providers,omitempty"`
	// Notifier picks where SHIPPED, DEPLOY_RESULT and DIGEST go: mailbox (the
	// default), webhook or none.
	Notifier notify.Config `yaml:"notifier,omitempty"`

	// path is the file this config was loaded from (for messages); "" if none.
	path string
}

// ProviderCreds names the environment variables holding each provider's token.
type ProviderCreds struct {
	HetznerTokenEnv string `yaml:"hetzner_token_env,omitempty"`
	VultrTokenEnv   string `yaml:"vultr_token_env,omitempty"`
	RenderTokenEnv  string `yaml:"render_token_env,omitempty"`
}

// DefaultEnvironments are the environment names `import` recognizes when
// splitting a provider resource name.
//
// The list is deliberately short. Every name here is one a project can never
// use as its own last segment, so adding a fashionable-sounding word costs
// more than it looks: with "test" in the list, a project genuinely called
// "acme-test" becomes unimportable. Extend it per-fleet via the config's
// `environments:` key rather than growing this.
var DefaultEnvironments = []string{"dev", "staging", "prod", "internal"}

// Envs returns the configured environment names, or the defaults.
func (c *Config) Envs() []string {
	if len(c.Environments) > 0 {
		return c.Environments
	}
	return DefaultEnvironments
}

// Defaults returns the baseline config before any file/env/flag overrides.
func Defaults() *Config {
	return &Config{
		RegistryPath:   "",
		DefaultSSHUser: "",
		Providers: ProviderCreds{
			HetznerTokenEnv: "HETZNER_TOKEN",
			VultrTokenEnv:   "VULTR_API_KEY",
			RenderTokenEnv:  "RENDER_API_KEY",
		},
	}
}

// ConfigDir returns ~/.houseparty (honoring HOUSEPARTY_HOME for tests).
func ConfigDir() string {
	if h := os.Getenv("HOUSEPARTY_HOME"); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".houseparty"
	}
	return filepath.Join(home, ".houseparty")
}

// Load reads config with full precedence resolution. registryFlag is the value
// of --registry (empty if unset).
func Load(registryFlag string) (*Config, error) {
	cfg := Defaults()

	path := filepath.Join(ConfigDir(), "config.yaml")
	if data, err := os.ReadFile(path); err == nil {
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		decoder.KnownFields(true)
		if err := decoder.Decode(cfg); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		cfg.path = path
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	if v := os.Getenv("HOUSEPARTY_REGISTRY"); v != "" {
		cfg.RegistryPath = v
	}
	if v := os.Getenv("HOUSEPARTY_TAILNET"); v != "" {
		cfg.Tailnet = v
	}
	if v := os.Getenv("HOUSEPARTY_WORKPLACE_PROTOCOLS"); v != "" {
		cfg.WorkplaceProtocolsPath = v
	}
	if registryFlag != "" {
		cfg.RegistryPath = registryFlag
	}

	if cfg.RegistryPath == "" {
		// Default: ./registry if it exists, else ~/.houseparty/registry.
		if fi, err := os.Stat("registry"); err == nil && fi.IsDir() {
			cfg.RegistryPath = "registry"
		} else {
			cfg.RegistryPath = filepath.Join(ConfigDir(), "registry")
		}
	}
	if abs, err := filepath.Abs(cfg.RegistryPath); err == nil {
		cfg.RegistryPath = abs
	}
	if cfg.StackDir == "" {
		if fi, err := os.Stat("stacks"); err == nil && fi.IsDir() {
			cfg.StackDir = "stacks"
		}
	}
	return cfg, nil
}

// SourcePath returns the config file that was loaded, or "" for defaults.
func (c *Config) SourcePath() string { return c.path }

// Save writes the config to ~/.houseparty/config.yaml, creating the dir.
func (c *Config) Save() error {
	dir := ConfigDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "config.yaml")
	return os.WriteFile(path, data, 0o644)
}
