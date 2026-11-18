package deploy

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
)

// AppEnvFile is the env file a compose deploy writes a service's env and
// secrets to, next to the compose file. It sits beside the bootstrap-owned .env rather than
// in it: houseparty owns every line of app.env and replaces it whole, so it
// never has to merge into a file an operator edits.
const AppEnvFile = "app.env"

const appEnvHeader = "# Managed by houseparty deploy and replaced on every deploy. Do not edit.\n"

// writeAppEnvCommand replaces app.env with the next chunk of stdin, 0600.
func writeAppEnvCommand(dir string) string {
	return writeFileCommand(AppEnvFile, 0o600, appEnvPath(dir))
}

func appEnvPath(dir string) string { return joinDir(dir, AppEnvFile) }

// AppEnvKeys returns the env var names a plan writes, sorted. It is the only
// view of app.env that is safe to show: dry-run, MCP and logs print these.
func (p *Plan) AppEnvKeys() []string {
	keys := slices.AppendSeq(slices.Collect(maps.Keys(p.AppEnv)), maps.Keys(p.AppEnvPlain))
	slices.Sort(keys)
	return slices.Compact(keys)
}

// HasAppEnv reports whether the plan writes app.env.
func (p *Plan) HasAppEnv() bool {
	return len(p.AppEnv) > 0 || len(p.AppEnvPlain) > 0
}

func hasAppEnv(svc *registry.Service) bool {
	return len(svc.Secrets) > 0 || len(svc.Env) > 0
}

// AppEnvPath is where the plan writes app.env on the box.
func (p *Plan) AppEnvPath() string {
	if p.Archive != nil {
		return appEnvPath(p.Archive.Dest)
	}
	return appEnvPath(p.Dir)
}

// RenderAppEnv resolves every pointer in the plan, adds the plain values, and
// returns the app.env contents to send on the remote command's stdin. It resolves all of them
// before returning anything, so one bad pointer stops the deploy before the box
// is touched. Errors name the key and the pointer's scheme, never a value.
func (p *Plan) RenderAppEnv(res secrets.Resolver) ([]byte, error) {
	return p.renderEnv(res, p.AppEnvKeys())
}

// EnvFileNames returns the extra env files a plan writes, sorted: the order
// the remote command reads them in.
func (p *Plan) EnvFileNames() []string {
	return slices.Sorted(maps.Keys(p.EnvFiles))
}

// EnvFilePath is where the plan writes the env file name on the box.
func (p *Plan) EnvFilePath(name string) string { return joinDir(p.Dir, name) }

// RenderEnvFile returns the contents of one extra env file: only its keys.
func (p *Plan) RenderEnvFile(res secrets.Resolver, name string) ([]byte, error) {
	keys := slices.Clone(p.EnvFiles[name])
	slices.Sort(keys)
	for _, k := range keys {
		_, plain := p.AppEnvPlain[k]
		_, secret := p.AppEnv[k]
		if !plain && !secret {
			return nil, fmt.Errorf("env file %s: key %s is not in the service's env or secrets", name, k)
		}
	}
	return p.renderEnv(res, keys)
}

// memoResolver resolves each pointer once, so a key in app.env and in an
// env file costs one lookup.
type memoResolver struct {
	secrets.Resolver
	seen map[string]string
}

func (m *memoResolver) Resolve(ptr string) (string, error) {
	if v, ok := m.seen[ptr]; ok {
		return v, nil
	}
	v, err := m.Resolver.Resolve(ptr)
	if err == nil {
		m.seen[ptr] = v
	}
	return v, err
}

func (p *Plan) renderEnv(res secrets.Resolver, keys []string) ([]byte, error) {
	var b strings.Builder
	b.WriteString(appEnvHeader)
	for _, k := range keys {
		ptr, secret := p.AppEnv[k]
		if !secret {
			enc, err := encodeEnvValue(p.AppEnvPlain[k])
			if err != nil {
				return nil, fmt.Errorf("env %s: %w", k, err)
			}
			fmt.Fprintf(&b, "%s=%s\n", k, enc)
			continue
		}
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
