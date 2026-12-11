package sheets

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// what says what a column holds and what it takes, for the model.
func what(c Column) string {
	switch c.Kind {
	case Dropdown:
		return "dropdown: " + strings.Join(c.Options, ", ")
	case Checkbox:
		return "checkbox, give true or false"
	case Date:
		return "date, give YYYY-MM-DD"
	case DateTime:
		return "date and time, give YYYY-MM-DD HH:MM"
	case Time:
		return "time, give HH:MM"
	case Percent:
		return "percent, give 12.5 for 12.5%"
	case Currency:
		return "amount, give digits"
	case Number:
		return "number, give digits"
	case Formula:
		return "worked out by a formula, cannot be written"
	case Ranged:
		return "dropdown whose choices are cells elsewhere, can be read but not written"
	case Custom:
		return "checkbox with its own ticked and unticked values, can be read but not written"
	case Blank:
		return "empty so far"
	}
	return "text"
}

// figure is a number as the card shows it: whole when it is, a percent as one.
func figure(n float64, c Column) string {
	if c.Kind == Percent {
		n *= 100
	}
	out := strconv.FormatFloat(n, 'f', 2, 64)
	out = strings.TrimSuffix(strings.TrimRight(out, "0"), ".")
	if c.Kind == Percent {
		out += "%"
	}
	return out
}

// Card describes the table for the model: where it is, its columns and what each takes, and the
// counts of its dropdowns and checkboxes.
func (t Table) Card(book string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Spreadsheet %q, tab %q: header in row %d, %d rows of entries", book, t.Tab.Title, t.Header+1, len(t.Rows))
	if len(t.Rows) > 0 {
		fmt.Fprintf(&b, " (rows %d to %d)", t.Rows[0].Number(), t.Rows[len(t.Rows)-1].Number())
	}
	if t.Totals >= 0 {
		fmt.Fprintf(&b, ", then a totals row (row %d), left out of the counts and totals here", t.Totals+1)
	}
	if t.More {
		b.WriteString(", and more below what was read, so counts and totals cover only the rows read")
	}
	b.WriteString(".\nColumns:\n")
	for _, c := range t.Columns {
		fmt.Fprintf(&b, "- %s (column %s): %s\n", c.Name, c.Letter, what(c))
	}
	for _, c := range t.Columns {
		if c.Kind != Number && c.Kind != Currency && c.Kind != Percent {
			continue
		}
		sum, count, low, high := 0.0, 0, 0.0, 0.0
		for _, r := range t.Rows {
			if n := r.Cell(c.Index).Number; n != nil {
				if count == 0 || *n < low {
					low = *n
				}
				if count == 0 || *n > high {
					high = *n
				}
				sum += *n
				count++
			}
		}
		if count > 0 {
			fmt.Fprintf(&b, "%s over %d rows: total %s, lowest %s, highest %s\n", c.Name, count, figure(sum, c), figure(low, c), figure(high, c))
		}
	}
	for _, c := range t.Columns {
		if c.Kind != Dropdown && c.Kind != Checkbox {
			continue
		}
		counts := t.Counts(c)
		parts := make([]string, 0, len(counts))
		for _, n := range counts[:min(len(counts), 12)] {
			parts = append(parts, fmt.Sprintf("%s %d", n.Value, n.Rows))
		}
		if len(counts) > 12 {
			parts = append(parts, fmt.Sprintf("and %d more values", len(counts)-12))
		}
		fmt.Fprintf(&b, "Rows by %s: %s\n", c.Name, strings.Join(parts, ", "))
	}
	return strings.TrimRight(b.String(), "\n")
}

// Line is one row for the model: its number and each named cell as the sheet shows it.
func (t Table) Line(r Row, clip func(string, int) string) string {
	parts := make([]string, 0, len(t.Columns))
	for _, c := range t.Columns {
		v := strings.TrimSpace(r.Cell(c.Index).Shown)
		if v == "" {
			continue
		}
		parts = append(parts, c.Name+": "+clip(v, 120))
	}
	return fmt.Sprintf("row %d | %s", r.Number(), strings.Join(parts, " | "))
}

// Lines are rows for the model, as many as fit in chars characters, and how many did not fit.
func (t Table) Lines(rows []Row, chars int, clip func(string, int) string) ([]string, int) {
	var out []string
	used := 0
	for i, r := range rows {
		l := t.Line(r, clip)
		if used+utf8.RuneCountInString(l)+1 > chars {
			return out, len(rows) - i
		}
		out = append(out, l)
		used += utf8.RuneCountInString(l) + 1
	}
	return out, 0
}
