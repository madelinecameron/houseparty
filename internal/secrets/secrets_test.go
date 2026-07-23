package secrets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvResolver(t *testing.T) {
	t.Setenv("HP_TEST_SECRET", "s3cr3t")
	r := &EnvResolver{}
	if !r.CanResolve("env://HP_TEST_SECRET") {
		t.Fatal("should resolve env scheme")
	}
	v, err := r.Resolve("env://HP_TEST_SECRET")
	if err != nil || v != "s3cr3t" {
		t.Fatalf("got %q, %v", v, err)
	}
	if _, err := r.Resolve("env://HP_MISSING_VAR"); err == nil {
		t.Fatal("expected error for missing var")
	}
}

func TestFileResolver(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secret")
	if err := os.WriteFile(p, []byte("filevalue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &FileResolver{}
	v, err := r.Resolve("file://" + p)
	if err != nil || v != "filevalue" {
		t.Fatalf("got %q, %v", v, err)
	}
}

func TestChainSelectsScheme(t *testing.T) {
	t.Setenv("HP_CHAIN", "ok")
	c := NewChain(&EnvResolver{}, &FileResolver{})
	if !c.CanResolve("env://HP_CHAIN") {
		t.Fatal("chain should resolve env")
	}
	v, err := c.Resolve("env://HP_CHAIN")
	if err != nil || v != "ok" {
		t.Fatalf("got %q, %v", v, err)
	}
	if _, err := c.Resolve("weird://x"); err == nil {
		t.Fatal("expected error for unknown scheme")
	}
}

func TestMask(t *testing.T) {
	if m := Mask("abc"); m != "•••" {
		t.Fatalf("short mask = %q", m)
	}
	long := Mask("postgres://user:pass@host/db")
	if strings.Contains(long, "pass") {
		t.Fatalf("mask leaked content: %q", long)
	}
	if !strings.HasPrefix(long, "po") {
		t.Fatalf("mask should keep a hint: %q", long)
	}
}
