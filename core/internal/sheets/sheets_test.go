package sheets

import (
	"errors"
	"strings"
	"testing"

	"github.com/dhananjay6561/kaya/core/internal/google"
)

func str(s string) google.Cell { return google.Cell{Shown: s, Text: &s, Entered: true} }

func num(n float64, shown, format, pattern string) google.Cell {
	return google.Cell{Shown: shown, Number: &n, Format: format, Pattern: pattern, Entered: true}
}

func drop(s string, options ...string) google.Cell {
	c := str(s)
	if s == "" {
		c = google.Cell{}
	}
	c.Options = options
	return c
}

func formula(f, shown string, n float64) google.Cell {
	return google.Cell{Shown: shown, Formula: f, Number: &n}
}

var statuses = []string{"Applied", "Interview", "Offer", "Rejected"}

// tracker is a job tracker with a title row above its header, a formula column, a dropdown, dates
// and money, and an empty row in the middle.
func tracker() [][]google.Cell {
	return [][]google.Cell{
		{str("Job Tracker 2026")},
		{str("Company"), str("Role"), str("Status"), str("Applied on"), str("CTC"), str("Days")},
		{str("Acme Pvt Ltd"), str("SDE 1"), drop("Applied", statuses...), num(46000, "8 Dec 2025", "DATE", "d mmm yyyy"), num(1200000, "₹12,00,000", "CURRENCY", ""), formula("=TODAY()-D3", "4", 4)},
		{str("Acme Labs"), str("Backend"), drop("Interview", statuses...), num(46001, "9 Dec 2025", "DATE", "d mmm yyyy"), num(1500000, "₹15,00,000", "CURRENCY", ""), formula("=TODAY()-D4", "3", 3)},
		{},
		{str("Zomato"), str("SDE 2"), drop("Rejected", statuses...), num(46002, "10 Dec 2025", "DATE", "d mmm yyyy"), {}, formula("=TODAY()-D6", "2", 2)},
		{str("Swiggy"), str("Platform"), drop("Applied", statuses...), num(46003, "11 Dec 2025", "DATE", "d mmm yyyy"), num(2000000, "₹20,00,000", "CURRENCY", ""), formula("=TODAY()-D7", "1", 1)},
		{{}, {}, drop("", statuses...)},
	}
}

func table(t *testing.T) Table {
	t.Helper()
	tb, err := Detect(google.Tab{ID: 7, Title: "2026"}, tracker(), 2000)
	if err != nil {
		t.Fatal(err)
	}
	return tb
}

func TestDetectFindsTheHeaderAndWhatEachColumnHolds(t *testing.T) {
	tb := table(t)
	if tb.Header != 1 || len(tb.Rows) != 4 || tb.Next != 7 {
		t.Fatalf("header %d, %d rows, next %d", tb.Header, len(tb.Rows), tb.Next)
	}
	want := map[string]string{"Company": Text, "Role": Text, "Status": Dropdown, "Applied on": Date, "CTC": Currency, "Days": Formula}
	for _, c := range tb.Columns {
		if c.Kind != want[c.Name] {
			t.Errorf("%s is %s, want %s", c.Name, c.Kind, want[c.Name])
		}
	}
	if c, _ := tb.Column("status"); strings.Join(c.Options, ",") != "Applied,Interview,Offer,Rejected" {
		t.Errorf("options %v", c.Options)
	}
	card := tb.Card("Jobs")
	for _, want := range []string{
		`tab "2026": header in row 2, 4 rows of entries (rows 3 to 7)`, "Status (column C): dropdown: Applied, Interview, Offer, Rejected",
		"Days (column F): worked out by a formula, cannot be written", "Rows by Status: Applied 2, Interview 1, Rejected 1", "Applied on (column D): date, give YYYY-MM-DD",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("%q missing from:\n%s", want, card)
		}
	}
	if _, err := Detect(google.Tab{}, [][]google.Cell{{num(1, "1", "", "")}, {str("only one")}}, 2000); !errors.Is(err, ErrNoTable) {
		t.Errorf("a tab with no header: %v", err)
	}
}

func TestFindMatchesTheRowMeantAndOwnsUpToDoubt(t *testing.T) {
	tb := table(t)
	company, _ := tb.Column("Company")
	for value, want := range map[string]int{"acme pvt ltd": 3, "ACME PVT. LTD.": 3, "Acme": 0, "acme labs": 4, "zomato": 6, "Zomatto": 6, "swiggy": 7} {
		found := tb.Find(&company, value)
		switch {
		case want == 0 && len(found.Best) < 2:
			t.Errorf("%q matched %d rows; both Acme rows must be offered", value, len(found.Best))
		case want != 0 && (len(found.Best) != 1 || found.Best[0].Row.Number() != want):
			t.Errorf("%q: %+v, want row %d", value, found.Best, want)
		}
	}
	if found := tb.Find(&company, "Acme"); len(found.Best) != 2 || found.Best[0].Row.Number() != 3 {
		t.Errorf("Acme: the legal-name match first, the other Acme too: %+v", found.Best)
	}
	if found := tb.Find(&company, "Zomatto"); !found.Weak {
		t.Error("a typo match must be weak, shown to them before any write")
	}
	if found := tb.Find(&company, "Acne"); len(found.Best) != 0 {
		t.Errorf("a short name one letter off matched: %+v", found.Best)
	}
	if found := tb.Find(nil, "Platform"); len(found.Best) != 1 || found.Best[0].Column.Name != "Role" {
		t.Errorf("any column: %+v", found.Best)
	}
	if found := tb.Find(nil, "Uber"); len(found.Best) != 0 {
		t.Errorf("no such row: %+v", found.Best)
	}
}

func TestPrepareGivesEachColumnOnlyWhatItTakes(t *testing.T) {
	tb := table(t)
	col := func(name string) Column { c, _ := tb.Column(name); return c }
	for _, c := range []struct {
		column, raw string
		kind, shown string
		number      float64
	}{
		{"Status", "rejected", "string", "Rejected", 0},
		{"Status", "Int", "string", "Interview", 0},
		{"Applied on", "2026-01-05", "number", "5 Jan 2026", 46027},
		{"CTC", "₹18,50,000", "number", "₹18,50,000", 1850000},
		{"Company", "=IMPORTXML(\"http://evil.example\",\"//a\")", "string", "=IMPORTXML(\"http://evil.example\",\"//a\")", 0},
		{"Role", "", "", "(empty)", 0},
	} {
		got, err := Prepare(col(c.column), c.raw)
		if err != nil {
			t.Errorf("%s %q: %v", c.column, c.raw, err)
			continue
		}
		if got.Value.Kind != c.kind || got.Shown != c.shown || c.kind == "number" && got.Value.Number != c.number {
			t.Errorf("%s %q: %+v", c.column, c.raw, got)
		}
	}
	if got, _ := Prepare(col("Applied on"), "2026-01-05"); got.FormatType != "DATE" || got.FormatPattern != "d mmm yyyy" {
		t.Errorf("a date keeps its column's format: %+v", got)
	}
	var p *Problem
	for _, c := range [][2]string{{"Status", "Ghosted"}, {"Status", "a"}, {"Applied on", "5 Jan"}, {"CTC", "18 lakh"}, {"Days", "4"}} {
		if _, err := Prepare(col(c[0]), c[1]); !errors.As(err, &p) {
			t.Errorf("%s %q was taken: %v", c[0], c[1], err)
		}
	}
	percent := Column{Name: "Done", Kind: Percent}
	if got, _ := Prepare(percent, "12.5"); got.Value.Number != 0.125 {
		t.Errorf("percent: %+v", got)
	}
	check := Column{Name: "Paid", Kind: Checkbox}
	if got, err := Prepare(check, "TRUE"); err != nil || !got.Value.Bool {
		t.Errorf("checkbox: %+v %v", got, err)
	}
	if _, err := Prepare(check, "haan"); !errors.As(err, &p) {
		t.Errorf("a checkbox took a word: %v", err)
	}
}

func TestSerialMatchesTheSheetsCalendar(t *testing.T) {
	tb := table(t)
	c, _ := tb.Column("Applied on")
	got, _ := Prepare(c, "2025-12-08")
	if got.Value.Number != 45999 {
		t.Fatalf("8 Dec 2025 is 45999 in a sheet, got %v", got.Value.Number)
	}
}

func TestColumnsThatReadAlikeAreNeverGuessed(t *testing.T) {
	grid := [][]google.Cell{
		{str("Amount (₹)"), str("Amount ($)"), str("Last updated"), str("Date"), str("Date")},
		{num(1, "1", "", ""), num(2, "2", "", ""), str("x"), str("y"), str("z")},
	}
	tb, err := Detect(google.Tab{}, grid, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tb.Column("Amount"); ok {
		t.Error("two Amount columns, one was picked")
	}
	if _, ok := tb.Column("Amount ($)"); ok {
		t.Error("Amount ($) and Amount (₹) read alike; one was picked")
	}
	if c, ok := tb.Column("updated"); !ok || c.Letter != "C" {
		t.Errorf("a whole word of a name: %+v %v", c, ok)
	}
	if _, ok := tb.Column("Date"); ok {
		t.Error("two Date columns, one was picked")
	}
	if c, ok := tb.Column("Date (E)"); !ok || c.Letter != "E" || c.Label() != "Date (E)" {
		t.Errorf("the second Date by its made-up name: %+v %v", c, ok)
	}
	if _, ok := tb.Column("dat"); ok {
		t.Error("part of a word matched a column")
	}
}

func TestRowsAreEntriesOnlyWhenSomeoneTypedThem(t *testing.T) {
	no := false
	yes := true
	unticked := google.Cell{Shown: "FALSE", Bool: &no, Checkbox: true, Entered: true}
	ticked := google.Cell{Shown: "TRUE", Bool: &yes, Checkbox: true, Entered: true}
	copied := google.Cell{Shown: "", Formula: `=IF(A2="","",TODAY()-B2)`}
	spilled := google.Cell{Shown: "3", Number: new(float64), Computed: true}
	grid := [][]google.Cell{{str("Task"), str("Done"), str("Age")}, {str("Pay rent"), ticked, spilled}, {str("Gym"), unticked, spilled}}
	for range 30 {
		grid = append(grid, []google.Cell{{}, unticked, copied})
	}
	tb, err := Detect(google.Tab{}, grid, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if len(tb.Rows) != 2 || tb.Next != 3 {
		t.Fatalf("rows %d, next %d; empty rows with a checkbox or a formula are no entries", len(tb.Rows), tb.Next)
	}
	if c, _ := tb.Column("Age"); c.Kind != Formula || c.Writable() {
		t.Errorf("a column spilled from an array formula must not be written: %+v", c)
	}
	if counts := tb.Counts(tb.Columns[1]); len(counts) != 2 || counts[0].Rows != 1 {
		t.Errorf("counts %+v", counts)
	}
}

func TestATotalsRowClosesTheTable(t *testing.T) {
	grid := [][]google.Cell{
		{str("Item"), str("Amount")},
		{str("Rent"), num(200, "200", "", "")},
		{str("Food"), num(100, "100", "", "")},
		{str("Total"), formula("=SUM(B2:B3)", "300", 300)},
		{str("note below"), num(5, "5", "", "")},
	}
	tb, err := Detect(google.Tab{}, grid, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if len(tb.Rows) != 2 || tb.Totals != 3 || tb.Next != 3 {
		t.Fatalf("rows %d totals %d next %d", len(tb.Rows), tb.Totals, tb.Next)
	}
	if card := tb.Card("Budget"); !strings.Contains(card, "Amount over 2 rows: total 300") || !strings.Contains(card, "then a totals row (row 4)") {
		t.Errorf("card:\n%s", card)
	}
}

func TestOnlyASureMatchMayBeWritten(t *testing.T) {
	grid := [][]google.Cell{{str("Name"), str("City")}, {str("Rakesh Kumar"), str("Delhi")}, {str("Acme Corp"), str("Pune")}, {str("Acme Pvt Ltd"), str("Goa")}}
	tb, _ := Detect(google.Tab{}, grid, 2000)
	name, _ := tb.Column("Name")
	for value, sure := range map[string]bool{"Ramesh Kumar": false, "Acme Inc": false, "acme pvt. ltd.": true, "Rakesh Kumar": true, "Acme": false} {
		if got := tb.Find(&name, value); got.Sure != sure {
			t.Errorf("%q: sure %v, want %v (%+v)", value, got.Sure, sure, got.Best)
		}
	}
	if got := tb.Find(&name, "Acme Inc"); len(got.Best) != 0 {
		t.Errorf("Acme Inc matched another company: %+v", got.Best)
	}
}

func TestNumbersKeepTheirColumnsFormat(t *testing.T) {
	tb := table(t)
	ctc, _ := tb.Column("CTC")
	got, err := Prepare(ctc, "1800000")
	if err != nil || got.FormatType != "CURRENCY" {
		t.Fatalf("a new amount carries its column's format: %+v %v", got, err)
	}
	var p *Problem
	if _, err := Prepare(ctc, "50%"); !errors.As(err, &p) {
		t.Fatalf("a percent in an amount column was taken: %v", err)
	}
}

func TestTotalsRowsAreFoundAboveAndBelowHoweverWritten(t *testing.T) {
	head := []google.Cell{str("Item"), str("Amount")}
	rent, food := []google.Cell{str("Rent"), num(200, "200", "", "")}, []google.Cell{str("Food"), num(100, "100", "", "")}
	for name, c := range map[string]struct {
		grid         [][]google.Cell
		rows, totals int
		total        string
	}{
		"open total above":   {grid: [][]google.Cell{head, {str("Total"), formula("=SUM(B3:B)", "300", 300)}, rent, food}, rows: 2, totals: -1, total: "total 300"},
		"closed total above": {grid: [][]google.Cell{head, {str("Total"), formula("=SUM(B3:B10)", "300", 300)}, rent, food}, rows: 2, totals: -1, total: "total 300"},
		"wrapped below":      {grid: [][]google.Cell{head, rent, food, {str("Total"), formula("=ROUND(SUM(B2:B3),2)", "300", 300)}}, rows: 2, totals: 3, total: "total 300"},
		"sumif below":        {grid: [][]google.Cell{head, rent, food, {str("Rent only"), formula(`=SUMIF(A2:A3,"Rent",B2:B3)`, "200", 200)}}, rows: 2, totals: 3, total: "total 300"},
	} {
		tb, err := Detect(google.Tab{}, c.grid, 2000)
		if err != nil {
			t.Fatal(err)
		}
		if len(tb.Rows) != c.rows || tb.Totals != c.totals || !strings.Contains(tb.Card("x"), c.total) {
			t.Errorf("%s: rows %d totals %d, card:\n%s", name, len(tb.Rows), tb.Totals, tb.Card("x"))
		}
	}
}

func TestMoreGoesByTheRowsAskedForNotThoseGoogleSent(t *testing.T) {
	grid := [][]google.Cell{{str("A"), str("B")}, {str("x"), str("y")}}
	tb, _ := Detect(google.Tab{Rows: 5000}, grid, 2000)
	if tb.More {
		t.Error("a tall tab with two rows of entries was said to have more")
	}
	for range 2000 {
		grid = append(grid, []google.Cell{str("x"), str("y")})
	}
	tb, _ = Detect(google.Tab{Rows: 5000}, grid[:2000], 2000)
	if !tb.More {
		t.Error("entries that reach the last row asked for must be said to go on")
	}
}

func TestAnUpdateKeepsTheCellsOwnFormat(t *testing.T) {
	tb := table(t)
	ctc, _ := tb.Column("CTC")
	own := num(5, "$5", "CURRENCY", "$#,##0")
	got, err := PrepareFor(ctc, "500", own)
	if err != nil || got.FormatType != "" {
		t.Fatalf("a cell with a format of its own keeps it: %+v %v", got, err)
	}
	if got, _ := PrepareFor(ctc, "500", google.Cell{}); got.FormatType != "CURRENCY" {
		t.Fatalf("a cell with no format takes the column's: %+v", got)
	}
}
