package sheets

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/dhananjay6561/kaya/core/internal/google"
)

// Problem is a value its column does not take, said so the model can fix it.
type Problem struct{ Message string }

func (p *Problem) Error() string { return p.Message }

func problemf(format string, a ...any) error { return &Problem{Message: fmt.Sprintf(format, a...)} }

// Typed is a value made ready for its column: what is written, with its number format, and how it
// reads to DJ.
type Typed struct {
	Value         google.Value
	FormatType    string
	FormatPattern string
	Shown         string
}

// Formats a value is given in by the model.
const (
	DayLayout   = "2006-01-02"
	WallLayout  = "2006-01-02 15:04"
	ClockLayout = "15:04"
)

// epoch is day 0 of a spreadsheet's dates.
var epoch = time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)

// serial is a date and time as the number a spreadsheet keeps it as.
func serial(t time.Time) float64 {
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	days := day.Sub(epoch).Hours() / 24
	return days + float64(t.Hour()*3600+t.Minute()*60)/86400
}

// number reads a number the way it is written in a sheet: commas between thousands, a currency
// mark or code before it, a percent sign after it.
func number(s string) (float64, bool, error) {
	s = strings.TrimSpace(s)
	percent := strings.HasSuffix(s, "%")
	s = strings.TrimSuffix(s, "%")
	s = strings.TrimLeft(s, "₹$€£¥ ")
	for _, code := range []string{"INR", "Rs.", "Rs", "USD"} {
		s = strings.TrimSpace(strings.TrimPrefix(s, code))
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, ",", ""), " ", "")
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false, problemf("%q is not a number; give digits only, such as 45000 or 12.5", s)
	}
	return n, percent, nil
}

// Prepare turns raw, a value as the model gives it, into what column c takes. An empty raw clears
// the cell. Dropdowns take only one of their choices, matched by letter case and spacing aside
// and then by a unique start of three letters or more; checkboxes true or false; dates YYYY-MM-DD; numbers digits.
// Anything else is a Problem that names what the column takes, and nothing is written.
func Prepare(c Column, raw string) (Typed, error) {
	raw = strings.TrimSpace(raw)
	if !c.Writable() {
		return Typed{}, problemf("%s is worked out by a formula, so it cannot be written; change the columns it is worked out from", c.Name)
	}
	if raw == "" {
		return Typed{Shown: "(empty)"}, nil
	}
	switch c.Kind {
	case Dropdown:
		return choice(c, raw)
	case Checkbox:
		switch strings.ToLower(raw) {
		case "true":
			return Typed{Value: google.Bool(true), Shown: "ticked"}, nil
		case "false":
			return Typed{Value: google.Bool(false), Shown: "not ticked"}, nil
		}
		return Typed{}, problemf("%s is a checkbox: give true to tick it or false to untick it", c.Name)
	case Date, DateTime, Time:
		return moment(c, raw)
	case Number, Currency, Percent:
		n, percent, err := number(raw)
		if err != nil {
			return Typed{}, err
		}
		if percent && c.Kind != Percent {
			return Typed{}, problemf("%s is not a percent column; give the number without %%", c.Name)
		}
		if c.Kind == Percent {
			// A percent column takes percentage points, with or without the sign: 12.5 is 12.5%.
			n /= 100
		}
		// The column's own format goes with the value, so a new row reads like the rest.
		return Typed{Value: google.Number(n), FormatType: c.FormatType, FormatPattern: c.Pattern, Shown: raw}, nil
	}
	return Typed{Value: google.String(raw), Shown: raw}, nil
}

func choice(c Column, raw string) (Typed, error) {
	want := fold(raw)
	var starts []string
	for _, o := range c.Options {
		if fold(o) == want {
			return Typed{Value: google.String(o), Shown: o}, nil
		}
		if len([]rune(want)) >= 3 && strings.HasPrefix(fold(o), want) {
			starts = append(starts, o)
		}
	}
	if len(starts) == 1 {
		return Typed{Value: google.String(starts[0]), Shown: starts[0]}, nil
	}
	return Typed{}, problemf("%q is not one of the choices of %s: %s. Use one of them exactly, or ask them which",
		raw, c.Name, strings.Join(c.Options, ", "))
}

func moment(c Column, raw string) (Typed, error) {
	layout, kind, what := DayLayout, "DATE", "a date as YYYY-MM-DD"
	switch c.Kind {
	case DateTime:
		layout, kind, what = WallLayout, "DATE_TIME", "a date and time as YYYY-MM-DD HH:MM"
	case Time:
		layout, kind, what = ClockLayout, "TIME", "a time as HH:MM"
	}
	t, err := time.Parse(layout, raw)
	if err != nil && c.Kind == DateTime {
		if t, err = time.Parse(DayLayout, raw); err == nil {
			layout = DayLayout
		}
	}
	if err != nil {
		return Typed{}, problemf("%s takes %s; %q is not one", c.Name, what, raw)
	}
	var n float64
	if c.Kind == Time {
		n = float64(t.Hour()*3600+t.Minute()*60) / 86400
	} else {
		if t.Year() < 1900 || t.Year() > 2200 {
			return Typed{}, problemf("%q is not a date that makes sense; check it with them", raw)
		}
		n = serial(t)
	}
	pattern := c.Pattern
	if c.FormatType != kind {
		pattern = ""
	}
	if pattern == "" {
		pattern = map[string]string{"DATE": "d mmm yyyy", "DATE_TIME": "d mmm yyyy h:mm am/pm", "TIME": "h:mm am/pm"}[kind]
	}
	return Typed{Value: google.Number(n), FormatType: kind, FormatPattern: pattern, Shown: t.Format(map[string]string{
		DayLayout: "2 Jan 2006", WallLayout: "2 Jan 2006 3:04 PM", ClockLayout: "3:04 PM",
	}[layout])}, nil
}
