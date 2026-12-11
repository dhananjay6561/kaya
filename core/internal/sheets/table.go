// Package sheets makes sense of a spreadsheet tab as a table: its header, what each column holds,
// its rows; finds the rows a request means, and turns a value into what its column takes. The
// model never names a cell: it names a row by what is in it and a column by its header, and this
// package does the rest, so a write lands where it was meant or does not happen.
package sheets

import (
	"errors"
	"fmt"
	"regexp"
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
	// Ranged is a dropdown whose choices are cells elsewhere, and Custom a checkbox with its own
	// ticked and unticked values: Kaya reads both and writes neither.
	Ranged = "dropdown from other cells"
	Custom = "checkbox with its own values"
)

// Column is one column of a table.
type Column struct {
	Index  int
	Name   string
	Letter string
	// Header is the header cell as it shows, before any name was made up for it.
	Header string
	Kind   string
	// Options are a dropdown's choices.
	Options []string
	// FormatType and Pattern are the number format its cells mostly have.
	FormatType string
	Pattern    string
	Filled     int
}

// Writable says whether a value may be written to the column at all.
func (c Column) Writable() bool { return c.Kind != Formula && c.Kind != Ranged && c.Kind != Custom }

// Label is the column as a question names it: its name and its letter.
func (c Column) Label() string {
	if strings.HasSuffix(c.Name, "("+c.Letter+")") {
		return c.Name
	}
	return c.Name + " (" + c.Letter + ")"
}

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
	// Next is the index of the row after the table's last entry: where a new row goes. Totals is
	// the index of a totals row closing the table, or -1. More says the entries may go on past
	// what was read.
	Next   int
	Totals int
	More   bool
	// Below is the row at Next as it is, where a new row goes: its cells can hold formulas or
	// formats already.
	Below Row
}

// ErrNoTable is a tab with no header row a table can be read from.
var ErrNoTable = errors.New("sheets: no header row")

// headerScan is how many rows from the top a header is looked for in.
const headerScan = 10

func text(c google.Cell) bool {
	return c.Text != nil && strings.TrimSpace(*c.Text) != "" && c.Formula == ""
}

var (
	// aggregateRe is a function that sums up cells, and rangeRe a run of cells of one column,
	// closed (B2:B9) or open (B2:B).
	aggregateRe = regexp.MustCompile(`(?i)\b(SUM|SUMIF|SUMIFS|SUBTOTAL|AVERAGE|AVERAGEIF|COUNT|COUNTA|COUNTIF|COUNTIFS|MIN|MAX|AGGREGATE)\s*\(`)
	rangeRe     = regexp.MustCompile(`(?i)\$?\b([A-Z]{1,3})\$?\d*\s*:\s*\$?([A-Z]{1,3})\$?\d*\b`)
)

// totals says whether row r sums up the table: one of its cells is a formula that adds up, counts
// or averages a run of the column it is in, however it is wrapped.
func totals(r Row, cols []Column) bool {
	for _, c := range cols {
		f := r.Cell(c.Index).Formula
		if f == "" || !aggregateRe.MatchString(f) {
			continue
		}
		for _, m := range rangeRe.FindAllStringSubmatch(f, -1) {
			if strings.EqualFold(m[1], c.Letter) && strings.EqualFold(m[2], c.Letter) {
				return true
			}
		}
	}
	return false
}

// Detect reads grid, the top left of a tab, as a table: the header is the first of the top rows
// with two or more cells of text, and the table's columns run to its last named one. A row is an
// entry when someone typed a value in it: formulas copied down and unticked checkboxes do not
// make one. A row that sums up a column ends the table, unless it comes before any entry, as a
// totals row kept above the rows does. asked is how many rows were read: the tab has more when
// it is taller.
func Detect(tab google.Tab, grid [][]google.Cell, asked int) (Table, error) {
	t := Table{Tab: tab, Header: -1, Totals: -1}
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
		shown := strings.Join(strings.Fields(header[i].Shown), " ")
		name := shown
		if name == "" {
			name = "Column " + google.ColumnName(i)
		}
		if seen[fold(name)] > 0 {
			name = fmt.Sprintf("%s (%s)", name, google.ColumnName(i))
		}
		seen[fold(name)]++
		t.Columns = append(t.Columns, Column{Index: i, Name: name, Letter: google.ColumnName(i), Header: shown})
	}
	t.Next = t.Header + 1
	for i := t.Header + 1; i < len(grid); i++ {
		r := Row{Index: i, Cells: grid[i]}
		if totals(r, t.Columns) {
			if len(t.Rows) == 0 {
				t.Next = i + 1
				continue
			}
			t.Totals = i
			break
		}
		for _, col := range t.Columns {
			if r.Cell(col.Index).Typed() {
				t.Rows = append(t.Rows, r)
				t.Next = i + 1
				break
			}
		}
	}
	t.Below = Row{Index: t.Next}
	if t.Next < len(grid) {
		t.Below.Cells = grid[t.Next]
	}
	// The entries go on past what was read only when the tab does and they reach the last rows
	// asked for; Google leaves trailing empty rows out, so what came back is no measure.
	t.More = tab.Rows > asked && t.Totals < 0 && t.Next >= asked-5
	for i := range t.Columns {
		t.Columns[i] = profile(t.Columns[i], t.Rows, grid, t.Header)
	}
	return t, nil
}

// profile works out what a column holds from its cells: a dropdown or checkbox by the cells'
// validation (the empty ones below the table too, where a new row will go), formulas when most
// filled cells are formulas or show values no one typed, then the number format most of its
// numbers have, else text.
func profile(c Column, rows []Row, grid [][]google.Cell, header int) Column {
	options := map[string][]string{}
	formats := map[string]int{}
	patterns := map[string]string{}
	formulas, numbers, checkboxes := 0, 0, 0
	ranged, custom := false, false
	for i := header + 1; i < len(grid); i++ {
		if c.Index >= len(grid[i]) {
			continue
		}
		cell := grid[i][c.Index]
		if len(cell.Options) > 0 {
			options[strings.Join(cell.Options, "\x00")] = cell.Options
		}
		ranged = ranged || cell.Ranged
		custom = custom || cell.Custom
		if cell.Checkbox {
			checkboxes++
		}
	}
	if c.Index < len(grid[header]) && grid[header][c.Index].Formula != "" {
		formulas++
	}
	for _, r := range rows {
		cell := r.Cell(c.Index)
		if cell.Empty() {
			continue
		}
		c.Filled++
		if cell.Formula != "" || cell.Computed {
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
	case c.Filled > 0 && formulas*2 > c.Filled, c.Filled == 0 && formulas > 0:
		c.Kind = Formula
	case ranged:
		c.Kind = Ranged
	case custom:
		c.Kind = Custom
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

// Column finds a column by its name, letter case, spacing and marks aside, or by whole words of
// its name. It is false when there is none, or when more than one could be meant: two headers
// that read alike are never told apart by guessing.
func (t Table) Column(name string) (Column, bool) {
	want := fold(name)
	if want == "" {
		return Column{}, false
	}
	var whole, part []Column
	for _, c := range t.Columns {
		switch {
		case fold(c.Name) == want, c.Header != "" && fold(c.Header) == want:
			whole = append(whole, c)
		case containsWords(fold(c.Name), want):
			part = append(part, c)
		}
	}
	if len(whole) == 1 {
		return whole[0], true
	}
	if len(whole) == 0 && len(part) == 1 {
		return part[0], true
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

// Headers are the header cells as they show, in order, to tell later whether the columns moved.
func (t Table) Headers() []string {
	out := make([]string, len(t.Columns))
	for i, c := range t.Columns {
		out[i] = c.Header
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
