package cli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdTags = &Command{
	Name:  "tags",
	Args:  "[project] [env]",
	Short: "Show the Tailscale tags each host should carry, and an ACL snippet",
	Long: `The registry is authoritative for tags; this derives, per host, the
Tailscale tags it should advertise and prints the command to apply them, plus a
consolidated ACL tagOwners snippet you can paste into your tailnet policy.

  houseparty tags
  houseparty tags acme prod`,
	Run: runTags,
}

func runTags(ctx *Context, args []string) error {
	reg, err := ctx.Registry()
	if err != nil {
		return err
	}
	envs, only, err := selectEnvs(reg, args)
	if err != nil {
		return err
	}
	if only != "" {
		return errWholeEnv("tags")
	}

	// host -> set of tags (a box may back multiple services).
	hostTags := map[string]map[string]bool{}
	allTags := map[string]bool{}
	for _, e := range envs {
		for _, s := range e.Services {
			if s.Host == "" || len(s.Tags) == 0 {
				continue
			}
			if hostTags[s.Host] == nil {
				hostTags[s.Host] = map[string]bool{}
			}
			for _, t := range s.Tags {
				hostTags[s.Host][t] = true
				allTags[t] = true
			}
		}
	}
	if len(hostTags) == 0 {
		fmt.Fprintln(ctx.Out, ui.Dim("no services with both a host and tags in scope"))
		return nil
	}

	fmt.Fprintln(ctx.Out, ui.Bold("Per-host tags"), ui.Dim("(run on each box; add the tagOwners below to your ACL first)"))
	for _, host := range sortedKeys(hostTags) {
		tags := sortedKeys(hostTags[host])
		fmt.Fprintf(ctx.Out, "  %s\n", ui.Cyan(host))
		// `tailscale set` has no --advertise-tags; the flag lives on `up`, and
		// re-tagging re-authenticates the node, so this cannot be a `set`.
		fmt.Fprintf(ctx.Out, "    sudo tailscale up --advertise-tags=%s\n", strings.Join(tags, ","))
	}

	fmt.Fprintln(ctx.Out)
	fmt.Fprintln(ctx.Out, ui.Bold("ACL tagOwners snippet"), ui.Dim("(paste into your tailnet policy)"))
	fmt.Fprintln(ctx.Out, aclSnippet(sortedKeys(allTags)))
	return nil
}

func aclSnippet(tags []string) string {
	var b strings.Builder
	b.WriteString("\t\"tagOwners\": {\n")
	for i, t := range tags {
		comma := ","
		if i == len(tags)-1 {
			comma = ""
		}
		b.WriteString(fmt.Sprintf("\t\t%q: [\"autogroup:admin\"]%s\n", t, comma))
	}
	b.WriteString("\t}")
	return b.String()
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
