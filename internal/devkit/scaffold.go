package devkit

import (
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/madelinecameron/houseparty/internal/shellquote"
)

//go:embed templates/*.mk templates/conformance.yml
var templates embed.FS

type Shape string

const (
	ShapeCompose Shape = "compose"
	ShapeProcess Shape = "process"
	ShapeHybrid  Shape = "hybrid"
)

var Shapes = []Shape{ShapeCompose, ShapeProcess, ShapeHybrid}

type Scaffold struct {
	Dir      string
	Makefile bool
	CI       bool
	Shape    Shape
	Port     int
	Health   string
	Test     string
	Run      string
}

type Plan struct {
	Dir   string
	Files []PlannedFile
}

type PlannedFile struct {
	Path    string
	Content string
}

// Render plans the requested files without touching disk.
func Render(s Scaffold) (Plan, error) {
	plan := Plan{Dir: s.Dir}
	if s.Makefile {
		body, err := renderMakefile(s)
		if err != nil {
			return plan, err
		}
		plan.Files = append(plan.Files, PlannedFile{Path: "Makefile", Content: body})
	}
	if s.CI {
		body, err := templates.ReadFile("templates/conformance.yml")
		if err != nil {
			return plan, err
		}
		plan.Files = append(plan.Files, PlannedFile{
			Path: filepath.Join(".github", "workflows", "dev-contract.yml"), Content: string(body),
		})
	}
	return plan, nil
}

func renderMakefile(s Scaffold) (string, error) {
	if !slices.Contains(Shapes, s.Shape) {
		return "", fmt.Errorf("unknown shape %q; want one of %v", s.Shape, Shapes)
	}
	if s.Shape != ShapeCompose && strings.TrimSpace(s.Run) == "" {
		return "", fmt.Errorf("provide the command that starts the app with --run")
	}
	if s.Port < 1 || s.Port > 65535 {
		return "", fmt.Errorf("--port must be between 1 and 65535")
	}
	if !strings.HasPrefix(s.Health, "/") || strings.ContainsAny(s.Health, "\r\n \t\"'\\#$`") {
		return "", fmt.Errorf("--health must be a URL path such as /healthz")
	}
	if strings.ContainsAny(s.Run+s.Test, "\r\n") {
		return "", fmt.Errorf("--run and --test must each be a single line")
	}
	raw, err := templates.ReadFile("templates/" + string(s.Shape) + ".mk")
	if err != nil {
		return "", err
	}
	verify, err := templates.ReadFile("templates/verify.mk")
	if err != nil {
		return "", err
	}
	var testTarget, verifyTest string
	if strings.TrimSpace(s.Test) != "" {
		testTarget = ".PHONY: test\n\n## test: the test suite\ntest:\n\t$(SHELL) -c " + quoteRecipe(s.Test) + "\n\n"
		verifyTest = "\t$(call verify_step,test,$(MAKE) --no-print-directory test)\n"
	}
	return strings.NewReplacer(
		"{{PORT}}", fmt.Sprint(s.Port),
		"{{HEALTH_PATH}}", s.Health,
		"{{TEST_TARGET}}", testTarget,
		"{{VERIFY_TEST}}", verifyTest,
		"{{RUN_COMMAND}}", quoteRecipe(s.Run),
	).Replace(string(raw) + string(verify)), nil
}

func quoteRecipe(command string) string {
	return shellquote.Quote(strings.ReplaceAll(command, "$", "$$"))
}

// Write creates missing scaffold files without overwriting existing entries.
func Write(plan Plan) (written, kept []string, err error) {
	if len(plan.Files) == 0 {
		return nil, nil, nil
	}
	root, err := os.OpenRoot(plan.Dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	for _, file := range plan.Files {
		if err := root.MkdirAll(filepath.Dir(file.Path), 0o755); err != nil {
			return written, kept, err
		}
		f, err := root.OpenFile(file.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			kept = append(kept, file.Path)
			continue
		}
		if err != nil {
			return written, kept, err
		}
		_, writeErr := f.WriteString(file.Content)
		if err := errors.Join(writeErr, f.Close()); err != nil {
			return written, kept, errors.Join(err, root.Remove(file.Path))
		}
		written = append(written, file.Path)
	}
	return written, kept, nil
}
