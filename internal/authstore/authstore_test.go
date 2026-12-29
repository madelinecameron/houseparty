package authstore

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

var now = time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)

func store(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOpeningAMissingStoreIsNotAnError(t *testing.T) {
	// A fresh machine has no credentials, and that is the normal first run
	// rather than a failure — the agent signs up and records what it used.
	s := store(t)
	if len(s.Credentials) != 0 {
		t.Fatalf("expected an empty store, got %d", len(s.Credentials))
	}
}

func TestAddAndGetRoundTripThroughDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	s, _ := Open(path)
	if err := s.Add(Credential{Project: "globex", Username: "agent@example.com", Password: "pw", Role: "member"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := again.Get("globex", "")
	if !ok || got.Password != "pw" {
		t.Fatalf("credential did not survive the round trip: %+v", got)
	}
}

func TestTheFileIsPrivate(t *testing.T) {
	// It holds passwords in plain text by design. The one protection it has is
	// filesystem permissions, so that protection had better be real.
	path := filepath.Join(t.TempDir(), "nested", "auth.json")
	s, _ := Open(path)
	_ = s.Add(Credential{Project: "p", Username: "u", Password: "pw"})
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("credential file is %o, want 0600", perm)
	}
	di, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if perm := di.Mode().Perm(); perm != 0o700 {
		t.Fatalf("credential directory is %o, want 0700", perm)
	}
}

func TestGetDefaultsToTheLeastPrivilegedSeat(t *testing.T) {
	// The default that matters: an agent handed owner rights for a task that
	// needed none will eventually delete something.
	s := store(t)
	_ = s.Add(Credential{Project: "p", Username: "owner@x", Role: "owner"})
	_ = s.Add(Credential{Project: "p", Username: "ro@x", Role: "readonly"})
	_ = s.Add(Credential{Project: "p", Username: "member@x", Role: "member"})

	got, _ := s.Get("p", "")
	if got.Role != "readonly" {
		t.Fatalf("default seat was %q, want readonly", got.Role)
	}
}

func TestAnUnknownRoleIsNotAssumedSafe(t *testing.T) {
	s := store(t)
	_ = s.Add(Credential{Project: "p", Username: "a@x", Role: "member"})
	_ = s.Add(Credential{Project: "p", Username: "b@x", Role: "wizard"})
	got, _ := s.Get("p", "")
	if got.Role != "member" {
		t.Fatalf("an unrecognised role outranked a known-safe one: got %q", got.Role)
	}
}

func TestAskingForARoleGetsThatRole(t *testing.T) {
	s := store(t)
	_ = s.Add(Credential{Project: "p", Username: "ro@x", Role: "readonly"})
	_ = s.Add(Credential{Project: "p", Username: "owner@x", Role: "owner"})
	got, ok := s.Get("p", "owner")
	if !ok || got.Username != "owner@x" {
		t.Fatalf("explicit role request ignored: %+v", got)
	}
}

func TestAddReplacesRatherThanDuplicating(t *testing.T) {
	s := store(t)
	_ = s.Add(Credential{Project: "p", Username: "u@x", Role: "member", Password: "old"})
	_ = s.Add(Credential{Project: "p", Username: "u@x", Role: "member", Password: "new"})
	if len(s.Credentials) != 1 {
		t.Fatalf("expected one credential, got %d", len(s.Credentials))
	}
	got, _ := s.Get("p", "")
	if got.Password != "new" {
		t.Fatalf("password was not replaced: %q", got.Password)
	}
}

func TestReplacingAPasswordKeepsTheConfirmationHistory(t *testing.T) {
	// Rotating a password should not make a credential that has worked for
	// months look like it has never been tried.
	s := store(t)
	_ = s.Add(Credential{Project: "p", Username: "u@x", Password: "old"})
	s.Worked("p", "u@x", now)
	_ = s.Add(Credential{Project: "p", Username: "u@x", Password: "new"})

	got, _ := s.Get("p", "")
	if got.WorkedAt.IsZero() {
		t.Fatal("confirmation history was erased by a password change")
	}
}

// --- the honesty properties --------------------------------------------------

func TestANeverConfirmedCredentialIsStale(t *testing.T) {
	// Written down but never used is exactly the case that should not be
	// trusted silently — it is a guess until something has logged in with it.
	c := Credential{Project: "p", Username: "u@x", AddedAt: now}
	if !c.Stale(now, StaleAfter) {
		t.Fatal("a credential that has never worked was reported as fresh")
	}
}

func TestConfirmingALoginMakesItFresh(t *testing.T) {
	s := store(t)
	_ = s.Add(Credential{Project: "p", Username: "u@x"})
	if !s.Worked("p", "u@x", now) {
		t.Fatal("Worked did not find the credential")
	}
	got, _ := s.Get("p", "")
	if got.Stale(now, StaleAfter) {
		t.Fatal("a credential confirmed this instant was reported stale")
	}
}

func TestAnOldConfirmationGoesStaleAgain(t *testing.T) {
	// The drift this guards is real: `make down -v` drops the volume, the
	// account is gone, and the entry survives looking authoritative.
	s := store(t)
	_ = s.Add(Credential{Project: "p", Username: "u@x"})
	s.Worked("p", "u@x", now.Add(-30*24*time.Hour))
	got, _ := s.Get("p", "")
	if !got.Stale(now, StaleAfter) {
		t.Fatal("a month-old confirmation was still treated as current")
	}
}

// --- housekeeping ------------------------------------------------------------

func TestForgetRemovesOnlyWhatWasNamed(t *testing.T) {
	s := store(t)
	_ = s.Add(Credential{Project: "p", Username: "a@x"})
	_ = s.Add(Credential{Project: "p", Username: "b@x"})
	_ = s.Add(Credential{Project: "other", Username: "c@x"})

	if n := s.Forget("p", "a@x"); n != 1 {
		t.Fatalf("forgot %d credentials, want 1", n)
	}
	if _, ok := s.Get("other", ""); !ok {
		t.Fatal("an unrelated project was forgotten")
	}
	if n := s.Forget("p", ""); n != 1 {
		t.Fatalf("forgetting the rest of the project removed %d, want 1", n)
	}
}

func TestAddRejectsIncompleteCredentials(t *testing.T) {
	s := store(t)
	if err := s.Add(Credential{Username: "u@x"}); err == nil {
		t.Error("a credential with no project was accepted")
	}
	if err := s.Add(Credential{Project: "p"}); err == nil {
		t.Error("a credential with no username was accepted")
	}
}

func TestProjectsAreListedOnce(t *testing.T) {
	s := store(t)
	_ = s.Add(Credential{Project: "p", Username: "a@x", Role: "member"})
	_ = s.Add(Credential{Project: "p", Username: "b@x", Role: "owner"})
	_ = s.Add(Credential{Project: "aaa", Username: "c@x"})
	got := s.Projects()
	if len(got) != 2 || got[0] != "aaa" || got[1] != "p" {
		t.Fatalf("projects listed as %v", got)
	}
}

func TestACorruptStoreSaysSoRatherThanLosingEverything(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("a corrupt store opened as empty, which would silently discard it on the next save")
	}
}

func TestSaveIsAtomic(t *testing.T) {
	// A half-written store would lose every credential at once. Cheap to
	// prevent, so it is prevented.
	path := filepath.Join(t.TempDir(), "auth.json")
	s, _ := Open(path)
	_ = s.Add(Credential{Project: "p", Username: "u@x", Password: "pw"})
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("the temporary file was left behind")
	}
}

func TestDefaultPathIsolatesCLIProfiles(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	legacyPath := filepath.Join(first, "auth.json")
	t.Setenv("HOUSEPARTY_AUTH_FILE", legacyPath)

	openProfile := func(home, wantPath string) *Store {
		t.Helper()
		t.Setenv("HOUSEPARTY_HOME", home)
		path, err := DefaultPath()
		if err != nil {
			t.Fatal(err)
		}
		if path != wantPath {
			t.Fatalf("cache path = %q, want %q", path, wantPath)
		}
		profile, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		return profile
	}

	save := func(s *Store, user string) {
		t.Helper()
		if err := s.Add(Credential{Project: "fictional", Username: user}); err != nil {
			t.Fatal(err)
		}
		if err := s.Save(); err != nil {
			t.Fatal(err)
		}
	}

	save(openProfile(first, legacyPath), "first@example.invalid")
	isolated := openProfile(second, filepath.Join(second, "auth.json"))
	if _, ok := isolated.Get("fictional", ""); ok {
		t.Fatal("second profile can read the first profile's login")
	}
	save(isolated, "second@example.invalid")

	for _, home := range []string{"", first} {
		entry, found := openProfile(home, legacyPath).Get("fictional", "")
		if !found || entry.Username != "first@example.invalid" {
			t.Fatal("first profile entry changed")
		}
	}
	entry, found := openProfile(second, filepath.Join(second, "auth.json")).Get("fictional", "")
	if !found || entry.Username != "second@example.invalid" {
		t.Fatal("second profile entry missing")
	}
}
