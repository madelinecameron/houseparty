// Package shellquote renders an argv as one string a POSIX shell will split
// back into the same argv.
//
// It exists because ssh does not preserve argv boundaries. `ssh host a b c`
// joins everything after the target with spaces and hands the remote login
// shell one string, which re-splits it on whitespace. Anything that builds a
// command locally as a []string and appends it to an ssh argv therefore loses
// every boundary and every layer of quoting it thought it had.
package shellquote

import "strings"

// Quote renders one argument so a POSIX shell reads it back as exactly this
// string. Single quotes suppress all interpretation, so the only case needing
// care is a single quote itself: close the run, emit an escaped quote, reopen.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Join renders a whole argv as one shell word sequence. Feeding the result to a
// shell reproduces argv exactly, whatever it contains.
func Join(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = Quote(a)
	}
	return strings.Join(quoted, " ")
}
