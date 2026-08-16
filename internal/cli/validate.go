package cli

import (
	"fmt"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdValidate = &Command{
	Name:  "validate",
	Args:  "",
	Short: "Parse and validate every manifest in the registry",
	Long:  `Load the whole registry and report any manifests that fail to parse or validate. Exit non-zero if any problems are found. Useful in CI on the registry repo.`,
	Run:   runValidate,
}

func runValidate(ctx *Context, args []string) error {
	reg, err := registry.Load(ctx.Cfg.RegistryPath)
	if err != nil {
		// Load returns partial results plus an aggregated error.
		fmt.Fprintln(ctx.Out, ui.Bad(err.Error()))
		if reg != nil {
			fmt.Fprintf(ctx.Out, ui.Dim("%d manifest(s) loaded successfully\n"), len(reg.Envs))
		}
		return fmt.Errorf("validation failed")
	}
	fmt.Fprintln(ctx.Out, ui.OK(fmt.Sprintf("all %d manifest(s) valid", len(reg.Envs))))
	for _, e := range reg.Envs {
		fmt.Fprintf(ctx.Out, "  %s  %s\n", ui.Bold(e.Key()), ui.Dim(relPath(ctx.Cfg.RegistryPath, e.SourceFile)))
	}
	return nil
}
