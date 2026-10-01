package deploy

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/madelinecameron/houseparty/internal/secrets"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// AppEnvFile is the env file a compose deploy writes a service's secrets to,
// next to the compose file. It sits beside the bootstrap-owned .env rather than
// in it: houseparty owns every line of app.env and replaces it whole, so it
// never has to merge into a file an operator edits.
const AppEnvFile = "app.env"

const appEnvHeader = "# Managed by houseparty deploy and replaced on every deploy. Do not edit.\n"

// writeAppEnvCommand replaces app.env with whatever arrives on stdin. mktemp
// creates the file 0600 in the same directory, so the mv is an atomic rename
// and the file is never readable by anyone else, not even briefly.
func writeAppEnvCommand(dir string) string {
	return fmt.Sprintf(
		"tmp=$(mktemp %s) && cat >\"$tmp\" && mv -f \"$tmp\" %s || { "+
			"rm -f \"$tmp\"; echo %s >&2; exit 1; }; ",
		shellquote.Quote(AppEnvFile+".XXXXXX"), shellquote.Quote(AppEnvFile),
		shellquote.Quote("deploy aborted: could not write "+appEnvPath(dir)))
}

func appEnvPath(dir string) string {
	if dir == "" {
		return AppEnvFile
	}
	return dir + "/" + AppEnvFile
}

// AppEnvKeys returns the env var names a plan writes, sorted. It is the only
// view of app.env that is safe to show: dry-run, MCP and logs print these.
func (p *Plan) AppEnvKeys() []string {
	return slices.Sorted(maps.Keys(p.AppEnv))
}

// AppEnvPath is where the plan writes app.env on the box.
func (p *Plan) AppEnvPath() string { return appEnvPath(p.Dir) }

// RenderAppEnv resolves every pointer in the plan and returns the app.env
// contents to send on the remote command's stdin. It resolves all of them
// before returning anything, so one bad pointer stops the deploy before the box
// is touched. Errors name the key and the pointer's scheme, never a value.
func (p *Plan) RenderAppEnv(res secrets.Resolver) ([]byte, error) {
	var b strings.Builder
	b.WriteString(appEnvHeader)
	for _, k := range p.AppEnvKeys() {
		ptr := p.AppEnv[k]
		v, err := res.Resolve(ptr)
		if err != nil {
			return nil, fmt.Errorf("secret %s (%s): %w", k, pointerScheme(ptr), err)
		}
		enc, err := encodeEnvValue(v)
		if err != nil {
			return nil, fmt.Errorf("secret %s (%s): %w", k, pointerScheme(ptr), err)
		}
		fmt.Fprintf(&b, "%s=%s\n", k, enc)
	}
	return []byte(b.String()), nil
}

func pointerScheme(ptr string) string {
	if s, _, ok := strings.Cut(ptr, "://"); ok {
		return s + "://"
	}
	return "unknown scheme"
}

// encodeEnvValue writes v as a double-quoted value in compose's env_file
// syntax. Double quotes are the only form that can carry every value: single
// quotes cannot end in a backslash, and unquoted values lose surrounding
// spaces and a trailing " #...". Inside double quotes compose expands both
// escapes and ${VAR}, so the backslash, the quote, $ and line breaks are all
// escaped; every other byte is copied as is.
func encodeEnvValue(v string) (string, error) {
	if strings.ContainsRune(v, 0) {
		return "", fmt.Errorf("value contains a NUL byte, which an environment variable cannot hold")
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(v); i++ {
		switch c := v[i]; c {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '$':
			b.WriteString(`\$`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}
