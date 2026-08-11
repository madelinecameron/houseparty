// Package devkit defines the local development contract: the fixed set of verbs
// every repository answers, so that an agent arriving at any project already
// knows how to start it.
//
// # Why a contract and not a runner
//
// This fleet is a Go binary, an Elixir service, a uv/Python pipeline, a .NET
// test suite, a Hugo site, an Expo app and a Unity editor. No single runner
// starts all of those, and Compose in particular cannot start a Unity editor or
// an Expo dev server without being contorted into something worse than the
// problem. So the contract is the interface and Compose is one implementation
// of it: `up` may be `docker compose up --wait` in one repo and `uv run flask`
// in the next, and nothing above cares which.
//
// # Why a Makefile
//
// Not because make is good. Because it is already installed everywhere, needs
// no bootstrap, is self-describing via `make help`, and half the fleet already
// uses it. Extending a convention that is already half-followed beats
// introducing a tool that has to reach 87 repositories.
//
// # The semantics are the hard part
//
// The verb names are the easy half and the part everyone gets right. The
// requirements attached to them below are the half that decides whether an
// agent can actually use a repository, and each one is written down because it
// is a failure that has actually happened rather than a hypothetical.
package devkit

import (
	"fmt"
	"strings"
)

// Verb is one command in the contract.
type Verb struct {
	Name     string
	Summary  string
	Required bool

	// Contract is the behaviour a conforming implementation must have. These
	// are not style notes: each is a property an agent depends on, and a repo
	// that skips one is worse than a repo with no target at all, because it
	// looks conformant and behaves unpredictably.
	Contract []string
}

// Verbs is the whole vocabulary. Keep it small: every verb added is a verb 87
// repositories have to implement, and an unimplemented verb that exists in the
// contract teaches an agent to distrust the contract.
var Verbs = []Verb{
	{
		Name:     "up",
		Summary:  "Start everything the project needs, and do not return until it is usable",
		Required: true,
		Contract: []string{
			"Blocks until the project is actually serving, not merely spawned. The " +
				"single most common agent failure is start, immediately probe, get " +
				"connection refused, and conclude the project is broken. `docker compose " +
				"up --wait` does this; anything else needs an explicit readiness poll.",
			"Idempotent. Agents retry. Running it twice must not start a second copy " +
				"of anything and must not exit non-zero.",
			"Starts dependencies too — database, cache, queue. 'up' means the project " +
				"works, not that one process is running.",
			"Exits non-zero if the project did not come up. A green exit code on a " +
				"broken start is the worst possible outcome, because everything " +
				"downstream then misattributes the failure.",
		},
	},
	{
		Name:     "down",
		Summary:  "Stop everything up started",
		Required: true,
		Contract: []string{
			"Idempotent, and succeeds when nothing is running.",
			"Preserves data by default. Destroying the database must be a separate, " +
				"explicitly-named target — an agent that wipes state while tidying up " +
				"has done real damage for no reason.",
		},
	},
	{
		Name:     "logs",
		Summary:  "Recent output from whatever up started",
		Required: true,
		Contract: []string{
			"Bounded by default. An unbounded `logs` will pull a hundred thousand " +
				"lines into an agent's context and end the session. Default to a tail " +
				"of roughly 200 lines or the last few minutes.",
			"Does not follow by default. Following blocks forever, and an agent that " +
				"blocks forever is an agent that has stopped.",
		},
	},
	{
		Name:     "status",
		Summary:  "Whether the project is up, in one line per component",
		Required: true,
		Contract: []string{
			"Exits zero when everything is up, non-zero otherwise, so it is usable " +
				"as a condition and not only as prose.",
			"Fast. This gets called far more often than anything else.",
		},
	},
	{
		Name:     "url",
		Summary:  "Where the project is listening",
		Required: true,
		Contract: []string{
			"Prints one URL per line, nothing else, so it can be read by a program " +
				"without parsing prose.",
			"This exists because agents otherwise guess localhost:3000 and are wrong. " +
				"It is the cheapest verb in the contract and removes an entire category " +
				"of wasted work.",
		},
	},
	{
		Name:     "test",
		Summary:  "The project's own test suite",
		Required: false,
		Contract: []string{
			"May assume `up` has run when the suite needs services; say so in `help` " +
				"if it does.",
		},
	},
	{
		Name:     "help",
		Summary:  "List the available targets",
		Required: true,
		Contract: []string{
			"The discoverable surface. An agent that can run `make help` does not " +
				"need this document.",
		},
	},
}

// Required returns the verbs a repository must implement to conform.
func Required() []Verb {
	var out []Verb
	for _, v := range Verbs {
		if v.Required {
			out = append(out, v)
		}
	}
	return out
}

// Lookup returns the named verb.
func Lookup(name string) (Verb, error) {
	for _, v := range Verbs {
		if v.Name == name {
			return v, nil
		}
	}
	return Verb{}, fmt.Errorf("%q is not a contract verb; known: %s", name, strings.Join(Names(), ", "))
}

// Names returns every verb name in contract order.
func Names() []string {
	out := make([]string, 0, len(Verbs))
	for _, v := range Verbs {
		out = append(out, v.Name)
	}
	return out
}
