// Package ui provides minimal, dependency-free terminal formatting: colors that
// respect NO_COLOR and non-TTY output, plus a simple aligned table.
package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
)

var enabled = colorEnabled()

func colorEnabled() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if os.Getenv("HOUSEPARTY_NO_COLOR") != "" {
		return false
	}
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// SetColor forces color on/off (used by tests and the --no-color flag).
func SetColor(on bool) { enabled = on }

const (
	reset  = "\033[0m"
	bold   = "\033[1m"
	dim    = "\033[2m"
	red    = "\033[31m"
	green  = "\033[32m"
	yellow = "\033[33m"
	blue   = "\033[34m"
	cyan   = "\033[36m"
	gray   = "\033[90m"
)

func wrap(code, s string) string {
	if !enabled {
		return s
	}
	return code + s + reset
}

func Bold(s string) string   { return wrap(bold, s) }
func Dim(s string) string    { return wrap(dim, s) }
func Red(s string) string    { return wrap(red, s) }
func Green(s string) string  { return wrap(green, s) }
func Yellow(s string) string { return wrap(yellow, s) }
func Blue(s string) string   { return wrap(blue, s) }
func Cyan(s string) string   { return wrap(cyan, s) }
func Gray(s string) string   { return wrap(gray, s) }

// Status glyphs for reconcile/health output.
func OK(s string) string   { return wrap(green, "✔ ") + s }
func Warn(s string) string { return wrap(yellow, "⚠ ") + s }
func Bad(s string) string  { return wrap(red, "✘ ") + s }
func Info(s string) string { return wrap(cyan, "• ") + s }

// Errorf prints a red "error:" line to stderr.
func Errorf(format string, a ...any) {
	fmt.Fprintln(os.Stderr, wrap(red, "error: ")+fmt.Sprintf(format, a...))
}

// Table renders rows in aligned columns. The first row is treated as a header.
type Table struct {
	rows [][]string
}

func NewTable(header ...string) *Table {
	t := &Table{}
	t.rows = append(t.rows, header)
	return t
}

func (t *Table) Row(cols ...string) { t.rows = append(t.rows, cols) }

func (t *Table) Render(w io.Writer) {
	if len(t.rows) == 0 {
		return
	}
	widths := make([]int, 0)
	for _, row := range t.rows {
		for i, c := range row {
			cw := visibleLen(c)
			if i >= len(widths) {
				widths = append(widths, cw)
			} else if cw > widths[i] {
				widths[i] = cw
			}
		}
	}
	for ri, row := range t.rows {
		var b strings.Builder
		for i, c := range row {
			cell := c
			if ri == 0 {
				cell = Bold(c)
			}
			b.WriteString(cell)
			if i < len(row)-1 {
				pad := widths[i] - visibleLen(c) + 2
				b.WriteString(strings.Repeat(" ", pad))
			}
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
}

// visibleLen counts runes excluding ANSI escape sequences.
func visibleLen(s string) int {
	n, inEsc := 0, false
	for _, r := range s {
		if inEsc {
			if r == 'm' {
				inEsc = false
			}
			continue
		}
		if r == '\033' {
			inEsc = true
			continue
		}
		n++
	}
	return n
}
