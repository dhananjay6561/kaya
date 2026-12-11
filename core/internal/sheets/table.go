// Package sheets makes sense of a spreadsheet tab as a table: its header, what each column holds,
// its rows; finds the rows a request means, and turns a value into what its column takes. The
// model never names a cell: it names a row by what is in it and a column by its header, and this
// package does the rest, so a write lands where it was meant or does not happen.
package sheets

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/dhananjay6561/kaya/core/internal/google"
)

// Kinds of column.
const (
	Text     = "text"
	Number   = "number"
	Currency = "currency"
	Percent  = "percent"
	Date     = "date"
	DateTime = "date and time"
	Time     = "time"
	Checkbox = "checkbox"
	Dropdown = "dropdown"
	Formula  = "formula"
	Blank    = "empty"
)

// Column is one column of a table.
type Column struct {
	Index  int
	Name   string
	Letter string
	Kind   string
	// Options are a dropdown's choices.
	Options []string
	// FormatType and Pattern are the number format its cells mostly have.
	FormatType string
	Pattern    string
	Filled     int
}

// Writable says whether a value may be written to the column: never to a column of formulas.
func (c Column) Writable() bool { return c.Kind != Formula }

// Row is one row of a table, by its index on the tab from 0.
type Row struct {
	Index int
	Cells []google.Cell
}

// Number is the row's number as the sheet shows it, from 1.
func (r Row) Number() int { return r.Index + 1 }

// Cell is the row's cell in column col, empty when the row is shorter.
func (r Row) Cell(col int) google.Cell {
	if col < len(r.Cells) {
		return r.Cells[col]
	}
	return google.Cell{}
}

// Table is a tab read as a table.
type Table struct {
	Tab     google.Tab
	Header  int
	Columns []Column
	Rows    []Row
	// Next is the index of the first row after the table's last row with anything in it: where a
	// new row goes. More says the tab has rows past what was read.
	Next int
	More bool
}

// ErrNoTable is a tab with no header row a table can be read from.
var ErrNoTable = errors.New("sheets: no header row")

// headerScan is how many rows from the top a header is looked for in.
const headerScan = 10

func text(c google.Cell) bool {
	return c.Text != nil && strings.TrimSpace(*c.Text) != "" && c.Formula == ""
}

// Detect reads grid, the top left of a tab, as a table: the header is the first of the top rows
// with two or more cells of text, and the table's columns run to its last named one.
func Detect(tab google.Tab, grid [][]google.Cell, more bool) (Table, error) {
	t := Table{Tab: tab, Header: -1, More: more}
	for i := 0; i < len(grid) && i < headerScan; i++ {
		named := 0
		for _, c := range grid[i] {
			if text(c) {
				named++
			}
		}
		if named >= 2 {
			t.Header = i
			break
		}
	}
	if t.Header < 0 {
		return Table{}, ErrNoTable
	}
	header := grid[t.Header]
	last := -1
	for i, c := range header {
		if !c.Empty() {
			last = i
		}
	}
	seen := map[string]int{}
	for i := 0; i <= last; i++ {
		name := strings.Join(strings.Fields(header[i].Shown), " ")
		if name == "" {
			name = "Column " + google.ColumnName(i)
		}
		if n := seen[strings.ToLower(name)]; n > 0 {
			name = fmt.Sprintf("%s (%s)", name, google.ColumnName(i))
		}
		seen[strings.ToLower(name)]++
		t.Columns = append(t.Columns, Column{Index: i, Name: name, Letter: google.ColumnName(i)})
	}
	t.Next = t.Header + 1
	for i := t.Header + 1; i < len(grid); i++ {
		r := Row{Index: i, Cells: grid[i]}
		filled := false
		for _, col := range t.Columns {
			if !r.Cell(col.Index).Empty() {
				filled = true
				break
			}
		}
		if filled {
			t.Rows = append(t.Rows, r)
			t.Next = i + 1
		}
	}
	for i := range t.Columns {
		t.Columns[i] = profile(t.Columns[i], t.Rows, grid, t.Header)
	}
	return t, nil
}

// profile works out what a column holds from its cells: a dropdown or checkbox by the cells'
// validation (the empty ones below the table too, where a new row will go), formulas when most
// filled cells are, then the number format most of its numbers have, else text.
func profile(c Column, rows []Row, grid [][]google.Cell, header int) Column {
	options := map[string][]string{}
	formats := map[string]int{}
	patterns := map[string]string{}
	formulas, numbers, checkboxes := 0, 0, 0
	look := func(cell google.Cell) {
		if len(cell.Options) > 0 {
			options[strings.Join(cell.Options, "\x00")] = cell.Options
		}
		if cell.Checkbox {
			checkboxes++
		}
	}
	for i := header + 1; i < len(grid); i++ {
		if c.Index < len(grid[i]) {
			look(grid[i][c.Index])
		}
	}
	for _, r := range rows {
		cell := r.Cell(c.Index)
		if cell.Empty() {
			continue
		}
		c.Filled++
		if cell.Formula != "" {
			formulas++
		}
		if cell.Number != nil {
			numbers++
			formats[cell.Format]++
			if patterns[cell.Format] == "" {
				patterns[cell.Format] = cell.Pattern
			}
		}
	}
	switch {
	case c.Filled > 0 && formulas*2 > c.Filled:
		c.Kind = Formula
	case len(options) > 0:
		c.Kind = Dropdown
		best := 0
		for _, o := range options {
			if len(o) > best {
				best, c.Options = len(o), o
			}
		}
	case checkboxes > 0:
		c.Kind = Checkbox
	case c.Filled == 0:
		c.Kind = Blank
	case numbers*2 > c.Filled:
		top, n := "", -1
		for f, count := range formats {
			if count > n || count == n && f < top {
				top, n = f, count
			}
		}
		c.FormatType, c.Pattern = top, patterns[top]
		c.Kind = map[string]string{"DATE": Date, "DATE_TIME": DateTime, "TIME": Time, "CURRENCY": Currency, "PERCENT": Percent}[top]
		if c.Kind == "" {
			c.Kind = Number
		}
	default:
		c.Kind = Text
	}
	return c
}

// Column finds a column by its name, letter case and spacing aside; false when there is none or
// more than one could be meant.
func (t Table) Column(name string) (Column, bool) {
	want := fold(name)
	for _, c := range t.Columns {
		if fold(c.Name) == want {
			return c, true
		}
	}
	var found []Column
	for _, c := range t.Columns {
		if strings.Contains(fold(c.Name), want) && want != "" {
			found = append(found, c)
		}
	}
	if len(found) == 1 {
		return found[0], true
	}
	return Column{}, false
}

// Names are the table's column names, in order.
func (t Table) Names() []string {
	out := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		out[i] = c.Name
	}
	return out
}

// Counts are how many rows hold each choice of a dropdown or checkbox column, most first, the
// empty ones last, so a question of how many is answered by code, never by the model counting.
func (t Table) Counts(c Column) []Count {
	counts := map[string]int{}
	order := []string{}
	for _, r := range t.Rows {
		v := strings.TrimSpace(r.Cell(c.Index).Shown)
		if v == "" {
			v = "(empty)"
		}
		if counts[v] == 0 {
			order = append(order, v)
		}
		counts[v]++
	}
	out := make([]Count, 0, len(order))
	for _, v := range order {
		out = append(out, Count{Value: v, Rows: counts[v]})
	}
	slices.SortStableFunc(out, func(a, b Count) int {
		switch {
		case a.Value == "(empty)" && b.Value != "(empty)":
			return 1
		case b.Value == "(empty)" && a.Value != "(empty)":
			return -1
		}
		return b.Rows - a.Rows
	})
	return out
}

// Count is how many rows hold a value.
type Count struct {
	Value string
	Rows  int
}
