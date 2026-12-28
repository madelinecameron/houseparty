// Package authstore remembers the credential an agent uses to log into a local
// development app — as a cache, deliberately, not as a source of truth.
//
// # Why a cache and not a vault
//
// The account these credentials refer to lives in a local development database.
// It is regenerable in seconds by signing up again, it is worthless anywhere
// else, and it disappears whenever somebody drops a volume. Encrypting it into
// git would buy nothing and add a key-management story to something that is
// cheaper to recreate than to protect.
//
// So this is a plain file in the user config directory (~/.config/houseparty
// on Linux, ~/Library/Application Support/houseparty on macOS; override with
// HOUSEPARTY_AUTH_FILE), mode 0600, never committed. A fresh machine has no credentials, the agent signs up through the
// app's own registration flow, and records what it used. That is the whole
// lifecycle.
//
// # Why it must be easy to disbelieve
//
// A store that can disagree with reality and does not say so is the same bug as
// a fleet scan that reports work already finished. `make down` on a volume, and
// the account named here is gone while the entry survives. So Get reports when
// the credential last actually worked, and the intended loop is:
//
//	get → try to log in → on failure: sign up, add, retry
//
// Nothing here verifies a credential. Verification means driving the app's
// login, which is the agent's job precisely because doing it through the front
// door is the point.
//
// # What this is not
//
// It is not for production credentials, and there is no code path here that
// would make it convenient to become that. Everything it holds is expected to
// be recreatable by signing up again.
package authstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Credential is one login for one project's local development app.
type Credential struct {
	Project  string `json:"project"`
	Username string `json:"username"`
	Password string `json:"password"`

	// Role is which seat this login occupies — "readonly", "member", "owner".
	// Default to the least privileged one that can do the job: an agent that
	// logs in as the owner by default will eventually delete something it did
	// not mean to, and most tasks never need the extra rights.
	Role string `json:"role,omitempty"`

	// TOTP is the shared secret when the account has two-factor enabled. Keeping
	// it here is not a bypass — it is exactly what a password manager holds, and
	// it keeps the agent on the same path a person walks.
	TOTP string `json:"totp,omitempty"`

	// URL is where this credential is meant to be used, when the project serves
	// more than one thing.
	URL string `json:"url,omitempty"`

	AddedAt time.Time `json:"added_at"`

	// WorkedAt is the last time the agent reported a successful login. Zero
	// means never confirmed — a credential that has been written down and never
	// used, which is worth knowing before trusting it.
	WorkedAt time.Time `json:"worked_at,omitempty"`

	Note string `json:"note,omitempty"`
}

// Stale reports whether this credential has gone long enough without a
// confirmed login that the agent should expect to re-register rather than be
// surprised. Advisory only.
func (c Credential) Stale(now time.Time, after time.Duration) bool {
	if c.WorkedAt.IsZero() {
		return true
	}
	return now.Sub(c.WorkedAt) > after
}

// StaleAfter is the default advisory age. A local dev database usually survives
// a working week; past that, expecting the account to still exist is optimism.
const StaleAfter = 7 * 24 * time.Hour

// Store is the on-disk credential cache.
type Store struct {
	path        string
	Credentials []Credential `json:"credentials"`
}

// DefaultPath is where the store lives when nothing overrides it.
func DefaultPath() (string, error) {
	if p := os.Getenv("HOUSEPARTY_AUTH_FILE"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "houseparty", "auth.json"), nil
}

// Open reads the store, returning an empty one if it does not exist yet.
func Open(path string) (*Store, error) {
	s := &Store{path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("%s is not readable as a credential store: %w", path, err)
	}
	s.path = path
	return s, nil
}

// Save writes the store back, creating the directory and keeping both it and
// the file private to the user.
//
// Written to a temporary file and renamed so an interrupted save cannot leave a
// truncated store — losing every credential to a half-write is recoverable but
// annoying, and the fix is three lines.
func (s *Store) Save() error {
	if s.path == "" {
		return errors.New("credential store has no path")
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Path is where this store is persisted.
func (s *Store) Path() string { return s.path }

// Get returns the credential for a project, preferring the requested role.
//
// When no role is asked for it returns the least privileged credential
// available, because that is the right default for an agent: most work does not
// need admin rights, and the cost of the wrong default is a deleted record.
func (s *Store) Get(project, role string) (Credential, bool) {
	var candidates []Credential
	for _, c := range s.Credentials {
		if !strings.EqualFold(c.Project, project) {
			continue
		}
		if role != "" && !strings.EqualFold(c.Role, role) {
			continue
		}
		candidates = append(candidates, c)
	}
	if len(candidates) == 0 {
		return Credential{}, false
	}
	sort.SliceStable(candidates, func(a, b int) bool {
		return privilege(candidates[a].Role) < privilege(candidates[b].Role)
	})
	return candidates[0], true
}

// privilege orders roles from least to most dangerous. Unknown roles sort
// between member and owner: an unrecognised role is not assumed to be safe.
func privilege(role string) int {
	switch strings.ToLower(role) {
	case "readonly", "viewer", "read":
		return 0
	case "member", "user", "":
		return 1
	case "admin", "owner", "superuser", "root":
		return 3
	default:
		return 2
	}
}

// Add records a credential, replacing any existing one for the same project,
// username and role.
func (s *Store) Add(c Credential) error {
	if strings.TrimSpace(c.Project) == "" {
		return errors.New("a credential needs a project")
	}
	if strings.TrimSpace(c.Username) == "" {
		return errors.New("a credential needs a username")
	}
	if c.AddedAt.IsZero() {
		c.AddedAt = time.Now()
	}
	for i, existing := range s.Credentials {
		if strings.EqualFold(existing.Project, c.Project) &&
			strings.EqualFold(existing.Username, c.Username) &&
			strings.EqualFold(existing.Role, c.Role) {
			// Keep the confirmation history: replacing a password because it was
			// rotated should not erase the fact that this login has worked before.
			if c.WorkedAt.IsZero() {
				c.WorkedAt = existing.WorkedAt
			}
			s.Credentials[i] = c
			return nil
		}
	}
	s.Credentials = append(s.Credentials, c)
	return nil
}

// Worked records that a login succeeded just now. This is what keeps the cache
// honest, and it is the agent's responsibility to call it — nothing else can
// know whether the front door actually opened.
func (s *Store) Worked(project, username string, at time.Time) bool {
	for i, c := range s.Credentials {
		if strings.EqualFold(c.Project, project) && strings.EqualFold(c.Username, username) {
			s.Credentials[i].WorkedAt = at
			return true
		}
	}
	return false
}

// Forget drops credentials for a project, optionally narrowed to one username.
// Returns how many went.
func (s *Store) Forget(project, username string) int {
	var kept []Credential
	removed := 0
	for _, c := range s.Credentials {
		match := strings.EqualFold(c.Project, project) &&
			(username == "" || strings.EqualFold(c.Username, username))
		if match {
			removed++
			continue
		}
		kept = append(kept, c)
	}
	s.Credentials = kept
	return removed
}

// Projects lists every project with a stored credential, sorted.
func (s *Store) Projects() []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range s.Credentials {
		if !seen[strings.ToLower(c.Project)] {
			seen[strings.ToLower(c.Project)] = true
			out = append(out, c.Project)
		}
	}
	sort.Strings(out)
	return out
}
