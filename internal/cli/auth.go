package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"houseparty/internal/authstore"
	"houseparty/internal/ui"
)

var cmdAuth = &Command{
	Name:  "auth",
	Args:  "<get|add|worked|list|forget> [project] [...]",
	Short: "Remember the login an agent uses for a local dev app",
	Long: `A cache of development logins, so an agent can sign into a local app the way a
person does instead of the app growing a back door for it.

  houseparty auth get acme                     # least-privileged seat
  houseparty auth get acme --role owner
  houseparty auth add acme agent@example.invalid pw  # --role, --totp, --url, --note
  houseparty auth worked acme agent@example.invalid  # confirm the login just worked
  houseparty auth list
  houseparty auth forget acme [username]

The store is a cache, not a source of truth. The account it names lives in a
local database, so dropping a volume deletes the account and leaves the entry
behind. ` + "`get`" + ` therefore reports how long it has been since the credential last
worked, and the intended loop is:

  get → try to log in → on failure: sign up through the app, add, retry

Nothing here verifies a credential; verification means driving the app's own
login, which is the agent's job because going through the front door is the
whole point. It lives in your user config directory at mode 0600 — 'auth list'
prints the path — and is not for production secrets.`,
	Run: runAuth,
}

func runAuth(ctx *Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: houseparty auth <get|add|worked|list|forget> [project]")
	}
	action, rest := args[0], args[1:]

	path, err := authstore.DefaultPath()
	if err != nil {
		return err
	}
	store, err := authstore.Open(path)
	if err != nil {
		return err
	}

	switch action {
	case "get":
		return authGet(ctx, store, rest)
	case "add":
		return authAdd(ctx, store, rest)
	case "worked":
		return authWorked(ctx, store, rest)
	case "list":
		return authList(ctx, store)
	case "forget":
		return authForget(ctx, store, rest)
	default:
		return fmt.Errorf("unknown auth action %q; want get, add, worked, list or forget", action)
	}
}

func authGet(ctx *Context, store *authstore.Store, args []string) error {
	pos, flags := splitFlags(args)
	if len(pos) == 0 {
		return fmt.Errorf("usage: houseparty auth get <project> [--role member]")
	}
	project := pos[0]

	role := flags["role"]
	if role == "" {
		// The registry may name a default seat for this project.
		if reg, err := ctx.Registry(); err == nil {
			for _, e := range reg.Envs {
				if strings.EqualFold(e.Project, project) && e.Dev != nil && e.Dev.Auth != "" {
					role = e.Dev.Auth
					break
				}
			}
		}
	}

	cred, ok := store.Get(project, role)
	if !ok {
		// A miss is the normal first run, not an error worth a stack trace: the
		// agent is expected to sign up and record what it used. Say where.
		signup := signupFor(ctx, project)
		if ctx.JSON {
			return writeJSON(ctx, map[string]any{
				"found": false, "project": project,
				"signup": signup,
				"next":   "register through the app's own signup flow, then `houseparty auth add`",
			})
		}
		fmt.Fprintf(ctx.Out, "no credential stored for %s\n", project)
		if signup != "" {
			fmt.Fprintf(ctx.Out, "  sign up at %s, then: houseparty auth add %s <user> <password>\n", signup, project)
		} else {
			fmt.Fprintf(ctx.Out, "  register through the app, then: houseparty auth add %s <user> <password>\n", project)
		}
		return nil
	}

	stale := cred.Stale(time.Now(), authstore.StaleAfter)
	if ctx.JSON {
		return writeJSON(ctx, map[string]any{
			"found": true, "project": cred.Project, "username": cred.Username,
			"password": cred.Password, "role": cred.Role, "totp": cred.TOTP,
			"url": cred.URL, "stale": stale, "worked_at": cred.WorkedAt,
			"note": cred.Note,
		})
	}
	fmt.Fprintf(ctx.Out, "%s  %s\n", cred.Username, ui.Dim(cred.Password))
	if cred.Role != "" {
		fmt.Fprintf(ctx.Out, "  role   %s\n", cred.Role)
	}
	if cred.URL != "" {
		fmt.Fprintf(ctx.Out, "  url    %s\n", cred.URL)
	}
	if cred.TOTP != "" {
		fmt.Fprintf(ctx.Out, "  totp   %s\n", ui.Dim("(shared secret stored)"))
	}
	switch {
	case cred.WorkedAt.IsZero():
		fmt.Fprintln(ctx.Out, "  "+ui.Warn("never confirmed — this has been written down but never used to log in"))
	case stale:
		fmt.Fprintln(ctx.Out, "  "+ui.Warn(fmt.Sprintf(
			"last worked %s ago — the dev database may have been reset since", humanSince(cred.WorkedAt))))
	default:
		fmt.Fprintf(ctx.Out, "  %s\n", ui.Dim("last worked "+humanSince(cred.WorkedAt)+" ago"))
	}
	return nil
}

func authAdd(ctx *Context, store *authstore.Store, args []string) error {
	pos, flags := splitFlags(args)
	if len(pos) < 3 {
		return fmt.Errorf("usage: houseparty auth add <project> <username> <password> [--role member] [--totp SECRET] [--url URL] [--note TEXT]")
	}
	cred := authstore.Credential{
		Project:  pos[0],
		Username: pos[1],
		Password: pos[2],
		Role:     flags["role"],
		TOTP:     flags["totp"],
		URL:      flags["url"],
		Note:     flags["note"],
	}
	if err := store.Add(cred); err != nil {
		return err
	}
	if err := store.Save(); err != nil {
		return err
	}
	role := cred.Role
	if role == "" {
		role = "member (assumed)"
	}
	fmt.Fprintf(ctx.Out, "%s\n", ui.OK(fmt.Sprintf("stored %s for %s as %s", cred.Username, cred.Project, role)))
	fmt.Fprintf(ctx.Out, "  %s\n", ui.Dim("confirm it with `houseparty auth worked` once a login succeeds"))
	return nil
}

func authWorked(ctx *Context, store *authstore.Store, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: houseparty auth worked <project> <username>")
	}
	if !store.Worked(args[0], args[1], time.Now()) {
		return fmt.Errorf("no stored credential for %s / %s", args[0], args[1])
	}
	if err := store.Save(); err != nil {
		return err
	}
	fmt.Fprintln(ctx.Out, ui.OK("confirmed — this credential is known to work as of now"))
	return nil
}

func authList(ctx *Context, store *authstore.Store) error {
	if ctx.JSON {
		return writeJSON(ctx, store.Credentials)
	}
	if len(store.Credentials) == 0 {
		fmt.Fprintf(ctx.Out, "no credentials stored (%s)\n", ui.Dim(store.Path()))
		return nil
	}
	now := time.Now()
	t := ui.NewTable("PROJECT", "USERNAME", "ROLE", "LAST WORKED")
	for _, c := range store.Credentials {
		when := "never"
		if !c.WorkedAt.IsZero() {
			when = humanSince(c.WorkedAt) + " ago"
		}
		if c.Stale(now, authstore.StaleAfter) {
			when = ui.Yellow(when)
		}
		role := c.Role
		if role == "" {
			role = "-"
		}
		t.Row(c.Project, c.Username, role, when)
	}
	t.Render(ctx.Out)
	fmt.Fprintf(ctx.Out, "\n%s\n", ui.Dim(store.Path()))
	return nil
}

func authForget(ctx *Context, store *authstore.Store, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: houseparty auth forget <project> [username]")
	}
	user := ""
	if len(args) > 1 {
		user = args[1]
	}
	n := store.Forget(args[0], user)
	if n == 0 {
		fmt.Fprintf(ctx.Out, "nothing stored for %s\n", args[0])
		return nil
	}
	if err := store.Save(); err != nil {
		return err
	}
	fmt.Fprintf(ctx.Out, "%s\n", ui.OK(fmt.Sprintf("forgot %d credential(s)", n)))
	return nil
}

// signupFor reports where the agent should register for this project, when the
// registry says.
func signupFor(ctx *Context, project string) string {
	reg, err := ctx.Registry()
	if err != nil {
		return ""
	}
	for _, e := range reg.Envs {
		if strings.EqualFold(e.Project, project) && e.Dev != nil {
			return e.Dev.Signup
		}
	}
	return ""
}

// splitFlags separates positional args from --key value / --key=value pairs.
func splitFlags(args []string) ([]string, map[string]string) {
	pos := []string{}
	flags := map[string]string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		key := strings.TrimLeft(a, "-")
		if k, v, ok := strings.Cut(key, "="); ok {
			flags[k] = v
			continue
		}
		if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			flags[key] = args[i+1]
			i++
			continue
		}
		flags[key] = "true"
	}
	return pos, flags
}

func writeJSON(ctx *Context, v any) error {
	enc := json.NewEncoder(ctx.Out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func humanSince(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "moments"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
