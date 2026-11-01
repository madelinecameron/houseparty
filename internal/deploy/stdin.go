package deploy

import (
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/madelinecameron/houseparty/internal/secrets"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// A compose deploy can have several things to deliver — app.env, deploy
// files, a registry password — and one ssh session to deliver them on. Each
// goes on stdin as a frame, its length in decimal on a line of its own and
// then exactly that many bytes. The remote script reads the length with the
// shell's `read` (which consumes a pipe one byte at a time, so never past the
// newline) and the body with `dd bs=1`, which never reads past it. `head -c`
// is only safe for the last frame (the registry password, a files deploy's
// tar): BSD and uutils head read ahead from a pipe and would eat the next
// frame. Nothing secret is ever in the script, only in the frames.

func frame(b []byte) []byte {
	return append([]byte(strconv.Itoa(len(b))+"\n"), b...)
}

// writeFileCommand replaces dest (relative to the working directory) with the
// next frame. mktemp creates the temp file 0600 beside dest, so nobody else can
// read it before the chmod, and the mv is an atomic rename. A short frame is
// caught by the size check rather than leaving a truncated file in place.
func writeFileCommand(dest string, mode fs.FileMode, display string) string {
	mkdir := ""
	if dir := path.Dir(dest); dir != "." {
		mkdir = "mkdir -p " + shellquote.Quote(dir) + " && "
	}
	return fmt.Sprintf(
		"tmp=; read -r n && %stmp=$(mktemp %s) && dd bs=1 count=\"$n\" of=\"$tmp\" 2>/dev/null && "+
			"[ $(wc -c <\"$tmp\") -eq \"$n\" ] && chmod %04o \"$tmp\" && mv -f \"$tmp\" %s || { "+
			"rm -f \"$tmp\"; echo %s >&2; exit 1; }; ",
		mkdir, shellquote.Quote(dest+".XXXXXX"), mode, shellquote.Quote(dest),
		shellquote.Quote("deploy aborted: could not write "+display))
}

// loginCommand pipes the next frame into `docker login --password-stdin`.
func loginCommand(host, username string) string {
	return fmt.Sprintf(
		"read -r n && head -c \"$n\" | docker login %s -u %s --password-stdin >/dev/null || { "+
			"echo %s >&2; exit 1; }; ",
		shellquote.Quote(host), shellquote.Quote(username),
		shellquote.Quote(fmt.Sprintf("deploy aborted: docker login to %s as %s failed (error above)", host, username)))
}

// HasStdin reports whether the remote command reads frames from stdin.
func (p *Plan) HasStdin() bool {
	return len(p.AppEnv) > 0 || len(p.EnvFiles) > 0 || len(p.Files) > 0 || p.Login != nil || p.Archive != nil
}

// RenderStdin builds everything the remote command reads, in the order it
// reads it: app.env, each extra env file, a files deploy's tar (already
// fetched), each deploy file, the registry password. Every secret is resolved and every file
// read before it returns, so a failure stops the deploy before the box is
// touched. Errors never carry a value.
func (p *Plan) RenderStdin(res secrets.Resolver, readFile func(string) ([]byte, error)) ([]byte, error) {
	var out []byte
	if a := p.Archive; a != nil && a.Rev == "" {
		return nil, fmt.Errorf("the archive from %s was not fetched", a.Checkout)
	}
	if len(p.AppEnv) > 0 {
		res = &memoResolver{Resolver: res, seen: map[string]string{}}
		env, err := p.RenderAppEnv(res)
		if err != nil {
			return nil, err
		}
		out = append(out, frame(env)...)
	}
	for _, name := range p.EnvFileNames() {
		env, err := p.RenderEnvFile(res, name)
		if err != nil {
			return nil, err
		}
		out = append(out, frame(env)...)
	}
	if a := p.Archive; a != nil {
		out = append(out, frame(a.Tar)...)
	}
	for _, f := range p.Files {
		b, err := readFile(f.Local)
		if err != nil {
			return nil, fmt.Errorf("deploy file %s: %w", f.Dest, err)
		}
		out = append(out, frame(b)...)
	}
	if l := p.Login; l != nil {
		pw, err := res.Resolve(l.Password)
		if err != nil {
			return nil, fmt.Errorf("registry password for %s (%s): %w", l.Host, pointerScheme(l.Password), err)
		}
		if strings.TrimRight(pw, "\r\n") == "" {
			return nil, fmt.Errorf("registry password for %s (%s) resolved to an empty value", l.Host, pointerScheme(l.Password))
		}
		out = append(out, frame([]byte(pw))...)
	}
	return out, nil
}
