package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrecedenceFlagOverEnvOverFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOUSEPARTY_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("registry_path: /from/file\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// File only.
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(cfg.RegistryPath) != "file" {
		t.Fatalf("file precedence: got %q", cfg.RegistryPath)
	}

	// Env overrides file.
	t.Setenv("HOUSEPARTY_REGISTRY", "/from/env")
	cfg, _ = Load("")
	if filepath.Base(cfg.RegistryPath) != "env" {
		t.Fatalf("env precedence: got %q", cfg.RegistryPath)
	}

	// Flag overrides env.
	cfg, _ = Load("/from/flag")
	if filepath.Base(cfg.RegistryPath) != "flag" {
		t.Fatalf("flag precedence: got %q", cfg.RegistryPath)
	}
}

func TestWorkplaceProtocolsEnvOverridesFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOUSEPARTY_HOME", home)
	if err := os.WriteFile(
		filepath.Join(home, "config.yaml"),
		[]byte("workplace_protocols_path: /from/file.yaml\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WorkplaceProtocolsPath != "/from/file.yaml" {
		t.Fatalf("file path = %q", cfg.WorkplaceProtocolsPath)
	}

	t.Setenv("HOUSEPARTY_WORKPLACE_PROTOCOLS", "/from/env.yaml")
	cfg, err = Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WorkplaceProtocolsPath != "/from/env.yaml" {
		t.Fatalf("environment path = %q", cfg.WorkplaceProtocolsPath)
	}
}

func TestLoadRejectsUnknownConfigKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOUSEPARTY_HOME", home)
	if err := os.WriteFile(
		filepath.Join(home, "config.yaml"),
		[]byte("unknown_contract_path: /stale/config.yaml\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(""); err == nil {
		t.Fatal("expected an unknown config key to fail")
	}
}

func TestDefaultsWhenNoConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOUSEPARTY_HOME", home)
	// Run from a temp cwd with no ./registry so the default falls to ~/.houseparty.
	wd := t.TempDir()
	old, _ := os.Getwd()
	defer os.Chdir(old)
	if err := os.Chdir(wd); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SourcePath() != "" {
		t.Fatalf("expected no source path, got %q", cfg.SourcePath())
	}
	if cfg.Providers.HetznerTokenEnv != "HETZNER_TOKEN" {
		t.Fatalf("default provider env wrong: %q", cfg.Providers.HetznerTokenEnv)
	}
}
