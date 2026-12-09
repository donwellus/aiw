// Package table contains generic primitives for rendering fixed-width text
// tables used by the CLI. Widths are measured in terminal display cells
// (grapheme clusters), not bytes or runes. ANSI escape sequences are not
// handled; callers must not rely on colored cells.
package table

import (
	"fmt"
	"io"
	"strings"

	"github.com/rivo/uniseg"
)

// Column describes a table column and how to extract its cell value from a row.
// Optional is a stable label for optional columns; selection order is defined by
// the caller-provided candidate slice.
type Column[T any] struct {
	Header   string
	Width    int
	Optional string
	Value    func(T) string
}

// DisplayWidth returns the number of terminal cells occupied by value.
func DisplayWidth(value string) int {
	return uniseg.StringWidth(value)
}

// Pad right-pads value with spaces up to width display cells. It never
// truncates.
func Pad(value string, width int) string {
	length := DisplayWidth(value)
	if length >= width {
		return value
	}
	return value + strings.Repeat(" ", width-length)
}

// Truncate normalizes whitespace, returns "-" for empty values and truncates
// with an ellipsis when needed. It operates on grapheme clusters measured in
// display cells, so it never cuts a glyph in half.
func Truncate(value string, width int) string {
	value = strings.Join(strings.Fields(value), " ")
	if value == "" {
		return "-"
	}
	if width <= 0 || DisplayWidth(value) <= width {
		return value
	}
	if width <= 1 {
		return "…"
	}
	var b strings.Builder
	remaining := value
	state := -1
	used := 0
	for remaining != "" {
		cluster, rest, clusterWidth, newState := uniseg.FirstGraphemeClusterInString(remaining, state)
		if used+clusterWidth > width-1 {
			break
		}
		b.WriteString(cluster)
		used += clusterWidth
		remaining = rest
		state = newState
	}
	return b.String() + "…"
}

// MeasureColumns sets each column width to the maximum of its current width,
// the header and all cell values, in display cells.
func MeasureColumns[T any](columns []Column[T], rows []T) {
	for i := range columns {
		columns[i].Width = max(columns[i].Width, DisplayWidth(columns[i].Header))
		for _, row := range rows {
			columns[i].Width = max(columns[i].Width, DisplayWidth(columns[i].Value(row)))
		}
	}
}

// ColumnsWidth sums the column widths plus 2 ASCII cells of separator between
// each pair of columns.
func ColumnsWidth[T any](columns []Column[T]) int {
	total := 0
	for i, column := range columns {
		if i > 0 {
			total += 2
		}
		total += column.Width
	}
	return total
}

// SelectOptional greedily includes optional columns in order while at least
// minRemaining display cells stay available after including the candidate. A
// candidate that does not fit does not prevent a smaller following candidate
// from being included.
func SelectOptional[T any](columns, candidates []Column[T], width, minRemaining int) []Column[T] {
	selected := append([]Column[T](nil), columns...)
	baseWidth := ColumnsWidth(selected)
	for _, candidate := range candidates {
		candidateWidth := baseWidth + 2 + candidate.Width
		if width-candidateWidth >= minRemaining {
			selected = append(selected, candidate)
			baseWidth = candidateWidth
		}
	}
	return selected
}

// PrintLine prints cells separated by two ASCII spaces. With padLast=true the
// last cell is also padded, so each line has exactly the sum of widths plus
// separators in display cells; with padLast=false the last cell is written
// as-is.
func PrintLine(out io.Writer, cells []string, widths []int, padLast bool) {
	for i, cell := range cells {
		if i > 0 {
			fmt.Fprint(out, "  ")
		}
		last := i == len(cells)-1
		if last && !padLast {
			fmt.Fprintln(out, cell)
			continue
		}
		fmt.Fprint(out, Pad(cell, widths[i]))
		if last {
			fmt.Fprintln(out)
		}
	}
}
