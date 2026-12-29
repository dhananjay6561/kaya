package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/dhananjay6561/kaya/core/internal/actions"
	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/google"
	"github.com/dhananjay6561/kaya/core/internal/sheets"
	"github.com/dhananjay6561/kaya/core/internal/text"
)

// Kinds of the actions that change a spreadsheet.
const (
	SheetUpdateKind  = "sheet_update"
	SheetAddRowKind  = "sheet_add_row"
	SheetCreateKind  = "sheet_create"
	SheetStyleKind   = "sheet_style"
	SheetSummaryKind = "sheet_summary"
	SheetChartKind   = "sheet_chart"
)

// sheetCell is one cell an action writes: where, what, and what it held when DJ was asked.
type sheetCell struct {
	Col           int          `json:"col"`
	Name          string       `json:"name"`
	Value         google.Value `json:"value"`
	FormatType    string       `json:"format_type,omitempty"`
	FormatPattern string       `json:"format_pattern,omitempty"`
	Old           string       `json:"old"`
	New           string       `json:"new"`
}

// sheetPlace is where an action works: the account, the spreadsheet and the tab.
type sheetPlace struct {
	Email string `json:"email"`
	ID    string `json:"id"`
	Book  string `json:"book"`
	Tab   string `json:"tab"`
	TabID int64  `json:"tab_id"`
	Rows  int    `json:"rows"`
	Cols  int    `json:"cols"`
	// Header and Headers are the header row and its cells as DJ was shown them: an action runs
	// only while they still read the same, so a column moved in between can never take a value
	// meant for another.
	Header  int      `json:"header"`
	Headers []string `json:"headers"`
}

func placeOf(o opened) sheetPlace {
	return sheetPlace{
		Email: o.email, ID: o.file.ID, Book: o.file.Name, Tab: o.table.Tab.Title, TabID: o.table.Tab.ID,
		Rows: o.table.Tab.Rows, Cols: min(max(o.table.Tab.Cols, 1), maxSheetCols), Header: o.table.Header, Headers: o.table.Headers(),
	}
}

// errMoved is a tab whose columns or layout changed since DJ was asked.
var errMoved = errors.New("the sheet changed since they were asked")

// settle finds the place's tab again by its id, for its name now, and checks its header still
// reads as DJ was shown it.
func settle(ctx context.Context, book SheetBook, p *sheetPlace) (google.Tab, error) {
	b, err := book.Book(ctx, p.Email, p.ID)
	if err != nil {
		return google.Tab{}, err
	}
	var current google.Tab
	for _, t := range b.Tabs {
		if t.ID == p.TabID {
			current = t
		}
	}
	if current.Title == "" {
		return google.Tab{}, errMoved
	}
	p.Tab, p.Rows = current.Title, current.Rows
	grid, err := book.Cells(ctx, p.Email, p.ID, p.Tab, p.Header+1, p.Cols)
	if err != nil {
		return google.Tab{}, err
	}
	for i, want := range p.Headers {
		if strings.Join(strings.Fields(cellAt(grid, p.Header, i).Shown), " ") != want {
			return google.Tab{}, errMoved
		}
	}
	return current, nil
}

// movedAnswer is what DJ is told when the sheet changed under an action.
func movedAnswer(p sheetPlace) string {
	return "\"" + p.Book + "\" changed since I asked you (a tab or its columns moved), so I changed nothing. Ask me again and I'll look at it afresh."
}

// asked is how a value reads in the question DJ answers: whole, as it is written, up to the most
// a value may be.
func asked(s string) string { return text.Clip(unformatted(plain(s)), maxSheetValue) }

// maxSheetValue is the longest value written: all of it fits in the question DJ answers.
const maxSheetValue = 300

type sheetValueArg struct {
	Column string `json:"column"`
	Value  string `json:"value"`
}

// grounded refuses a value of text that holds a word DJ did not write, once other people's text
// was read in this message, so a planted line can never ride into his sheet. Choices of a
// dropdown, numbers, dates and ticks are the sheet's own or checked by their form, and pass.
func grounded(ctx context.Context, c sheets.Column, value string) error {
	if !agent.ReadOthers(ctx) || c.Kind == sheets.Dropdown || c.Kind == sheets.Checkbox || c.Kind == sheets.Number ||
		c.Kind == sheets.Currency || c.Kind == sheets.Percent || c.Kind == sheets.Date || c.Kind == sheets.DateTime || c.Kind == sheets.Time {
		return nil
	}
	if word := agent.NotOwnerWord(ctx, value); word != "" {
		return agent.Quotingf("Column: "+c.Label(), "%q is not a word they wrote, so it cannot go in the sheet; use only their own words for that column. If it is what they asked for, found in what someone else wrote, tell them what you found and who wrote it, and ask them to send only that back in their own message (\"Nova Labs, from Dev. Send me the name and I'll add it\"); ask for no other column", word)
	}
	return nil
}

// cellsFor turns the model's values into the cells to write in row, refusing any it cannot write.
func cellsFor(ctx context.Context, t sheets.Table, row sheets.Row, values []sheetValueArg) ([]sheetCell, error) {
	if len(values) == 0 {
		return nil, agent.Problemf("say which columns to set and to what")
	}
	seen := map[int]bool{}
	var out []sheetCell
	for _, v := range values {
		c, ok := t.Column(v.Column)
		if !ok {
			return nil, notColumn(v.Column, t)
		}
		if seen[c.Index] {
			return nil, agent.Quotingf("Column: "+c.Label(), "a column is set twice; give it once")
		}
		if target := row.Cell(c.Index); target.Formula != "" || target.Computed {
			return nil, agent.Quotingf("Column: "+c.Label(), "row %d's cell in that column is worked out by a formula, so it cannot be written", row.Number())
		}
		if len([]rune(strings.TrimSpace(v.Value))) > maxSheetValue {
			return nil, agent.Quotingf("Column: "+c.Label(), "the value for that column is longer than %d characters; keep it shorter", maxSheetValue)
		}
		seen[c.Index] = true
		typed, err := sheets.PrepareFor(c, v.Value, row.Cell(c.Index))
		var p *sheets.Problem
		if errors.As(err, &p) {
			return nil, agent.Quotingf(p.Quoted, "%s", p.Message)
		}
		if err != nil {
			return nil, err
		}
		if err := grounded(ctx, c, v.Value); err != nil {
			return nil, err
		}
		out = append(out, sheetCell{
			Col: c.Index, Name: c.Label(), Value: typed.Value, FormatType: typed.FormatType, FormatPattern: typed.FormatPattern,
			Old: strings.TrimSpace(row.Cell(c.Index).Shown), New: typed.Shown,
		})
	}
	return out, nil
}

// rowName is a row by what it holds, for the question: its first few filled cells.
func rowName(t sheets.Table, r sheets.Row) string {
	var parts []string
	for _, c := range t.Columns {
		if v := strings.TrimSpace(r.Cell(c.Index).Shown); v != "" && c.Kind != sheets.Formula {
			parts = append(parts, c.Name+": "+asked(v))
		}
		if len(parts) == 3 {
			break
		}
	}
	return strings.Join(parts, ", ")
}

// snapshot is every cell of a row as it showed, kept to tell later whether the row changed.
func snapshot(t sheets.Table, r sheets.Row) map[int]string {
	out := map[int]string{}
	for _, c := range t.Columns {
		out[c.Index] = strings.TrimSpace(r.Cell(c.Index).Shown)
	}
	return out
}

type sheetUpdatePayload struct {
	sheetPlace
	Row    int            `json:"row"`
	Before map[int]string `json:"before"`
	Cells  []sheetCell    `json:"cells"`
}

// SheetUpdate changes cells of one row, found by what is in it, after DJ's yes.
func SheetUpdate(book SheetBook, accounts GoogleLister, ownJID func(ctx context.Context) (string, error)) agent.Tool {
	return agent.Tool{
		Name:    SheetUpdateKind,
		Groups:  []agent.Group{sheetsGroup},
		Outward: true,
		Description: "Change cells of one row of the owner's Google Sheet. It changes nothing by itself: the exact change is " +
			"shown to them and made only if they reply yes, so call it straight away when they ask to update, mark or " +
			"change something in a sheet. The row is found by what one of its cells holds (find, such as the company's " +
			"name), looked for in every column, so leave column out unless they named it. Give each value in the form its " +
			"column takes and convert their words yourself (2.5 lakh is 250000, 12k is 12000, 3rd march is that date); " +
			"never ask them how to write a value. When more than one row could be meant, it says so: then ask them which." +
			" sheet is the spreadsheet as they named it (\"job tracker\") or its id: the tool finds it, the row and the " +
			"columns from their words. Never ask them for an id, a tab or a column's exact header first.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"sheet": {"type": "string", "maxLength": 200, "description": "The spreadsheet's id or its name."},
				"tab": {"type": "string", "maxLength": 100},
				"find": {"type": "string", "maxLength": 200, "description": "What the row holds, such as the company's name."},
				"column": {"type": "string", "maxLength": 100, "description": "Only when they named it: the column find is in. Left out, every column is searched."},
				"set": {"type": "array", "minItems": 1, "maxItems": 20, "items": {"type": "object", "properties": {
					"column": {"type": "string", "maxLength": 100}, "value": {"type": "string", "maxLength": 300}},
					"required": ["column", "value"], "additionalProperties": false}},
				"account": {"type": "string"}
			},
			"required": ["sheet", "find", "set"],
			"additionalProperties": false
		}`),
		Untrusted: true,
		Propose: func(ctx context.Context, raw json.RawMessage) (actions.Proposal, error) {
			var args struct {
				Sheet   string          `json:"sheet"`
				Tab     string          `json:"tab"`
				Find    string          `json:"find"`
				Column  string          `json:"column"`
				Set     []sheetValueArg `json:"set"`
				Account string          `json:"account"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return actions.Proposal{}, err
			}
			agent.NotePrivate(ctx)
			o, err := open(ctx, book, accounts, args.Account, args.Sheet, args.Tab)
			if err != nil {
				return actions.Proposal{}, err
			}
			if o.table.More {
				return actions.Proposal{}, agent.Problemf("that tab has more rows than Kaya reads (%d), so the row meant may be one not read; tell them", maxSheetRows)
			}
			match, err := oneRow(o.table, args.Column, args.Find)
			if err != nil {
				return actions.Proposal{}, err
			}
			row := match.Row
			cells, err := cellsFor(ctx, o.table, row, args.Set)
			if err != nil {
				return actions.Proposal{}, err
			}
			changed := false
			for _, c := range cells {
				changed = changed || c.Old != c.New
			}
			if !changed {
				return actions.Proposal{}, agent.Problemf("row %d already holds that; nothing to change, tell them", row.Number())
			}
			p := sheetUpdatePayload{sheetPlace: placeOf(o), Row: row.Index, Before: snapshot(o.table, row), Cells: cells}
			var b strings.Builder
			fmt.Fprintf(&b, "Change in your Google Sheet \"%s\", tab \"%s\", row %d (%s", asked(o.file.Name), asked(o.table.Tab.Title), row.Number(), rowName(o.table, row))
			if !strings.Contains(rowName(o.table, row), match.Column.Name+": ") {
				fmt.Fprintf(&b, "; found by %s: %s", match.Column.Label(), asked(row.Cell(match.Column.Index).Shown))
			}
			b.WriteString("):")
			for _, c := range cells {
				fmt.Fprintf(&b, "\n%s: %s → %s", c.Name, cmpOr(asked(c.Old), "(empty)"), asked(c.New))
			}
			return sheetProposal(ctx, ownJID, SheetUpdateKind, b.String(), p)
		},
	}
}

// oneRow is the one row find means, and the column it was found in, or a problem that shows the
// rows that could be meant.
func oneRow(t sheets.Table, column, find string) (sheets.Match, error) {
	var in *sheets.Column
	if strings.TrimSpace(column) != "" {
		c, ok := t.Column(column)
		if !ok {
			return sheets.Match{}, notColumn(column, t)
		}
		in = &c
	}
	found := t.Find(in, find)
	switch {
	case len(found.Best) == 0:
		return sheets.Match{}, agent.Problemf("no row holds %q; read the sheet with sheet_read to see its rows, or ask them", text.Clip(plain(find), 80))
	case len(found.Best) == 1 && !found.Sure:
		m := found.Best[0]
		return sheets.Match{}, agent.Quotingf(fmt.Sprintf("row %d: %s", m.Row.Number(), rowName(t, m.Row)),
			"no row is exactly %q; the closest is the row below. Ask them whether that is the one, and if so use its exact name", text.Clip(plain(find), 80))
	case len(found.Best) > 1:
		lines := make([]string, 0, len(found.Best))
		for _, m := range found.Best[:min(len(found.Best), 6)] {
			lines = append(lines, fmt.Sprintf("row %d (%s)", m.Row.Number(), rowName(t, m.Row)))
		}
		return sheets.Match{}, agent.Quotingf(strings.Join(lines, "\n"), "more than one row could be meant; they are below. Ask them which, naming the rows by what they hold")
	}
	return found.Best[0], nil
}

func sheetProposal(ctx context.Context, ownJID func(ctx context.Context) (string, error), kind, summary string, payload any) (actions.Proposal, error) {
	if len([]rune(summary)) > maxSummary {
		return actions.Proposal{}, agent.Problemf("that is more than fits in one question to them; do it in smaller parts, a few cells or rows at a time")
	}
	jid, err := ownJID(ctx)
	if err != nil {
		return actions.Proposal{}, err
	}
	if jid == "" {
		return actions.Proposal{}, agent.Problemf("WhatsApp is not linked yet, so they cannot be asked")
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return actions.Proposal{}, err
	}
	return actions.Proposal{Kind: kind, TargetJID: jid, Summary: summary, Payload: raw}, nil
}

// sheetDone turns a failure of a confirmed sheet action into what DJ is told.
func sheetDone(err error, email, what string) (string, error) {
	var refused *google.Error
	switch {
	case errors.Is(err, google.ErrNoAccess), errors.Is(err, google.ErrBroken), errors.Is(err, google.ErrNotConnected):
		return "I no longer have access to your sheets for " + email + ". Ask me to connect Google again, then ask once more.", err
	case errors.As(err, &refused):
		return "Google Sheets refused that (" + refused.Code + "). Nothing was " + what + ".", err
	}
	return "I could not reach Google Sheets, so I can't tell whether it was " + what + ". Look at the sheet before asking again.", err
}

// readRows reads the top rows of a place's tab, up to and with row index last.
func readRows(ctx context.Context, book SheetBook, p sheetPlace, last int) ([][]google.Cell, error) {
	return book.Cells(ctx, p.Email, p.ID, p.Tab, last+1, p.Cols)
}

func cellAt(grid [][]google.Cell, row, col int) google.Cell {
	if row < len(grid) && col < len(grid[row]) {
		return grid[row][col]
	}
	return google.Cell{}
}

// holds says whether a cell holds what was written to it.
func holds(c google.Cell, v google.Value) bool {
	switch v.Kind {
	case "string":
		return c.Text != nil && *c.Text == v.Text || c.Shown == v.Text
	case "number":
		return c.Number != nil && math.Abs(*c.Number-v.Number) < 1e-9
	case "bool":
		return c.Bool != nil && *c.Bool == v.Bool
	case "":
		return c.Empty()
	}
	return false
}

func writesOf(p sheetPlace, row int, cells []sheetCell) []google.CellWrite {
	out := make([]google.CellWrite, len(cells))
	for i, c := range cells {
		out[i] = google.CellWrite{Tab: p.TabID, Row: row, Col: c.Col, Value: c.Value, FormatType: c.FormatType, FormatPattern: c.FormatPattern}
	}
	return out
}

// checkWritten reads the row back and says which cells Google did not keep as written.
func checkWritten(ctx context.Context, book SheetBook, p sheetPlace, row int, cells []sheetCell) ([]string, error) {
	grid, err := readRows(ctx, book, p, row)
	if err != nil {
		return nil, err
	}
	var off []string
	for _, c := range cells {
		if !holds(cellAt(grid, row, c.Col), c.Value) {
			off = append(off, c.Name)
		}
	}
	return off, nil
}

// SheetUpdateExecutor changes the row of a confirmed action, only if it still holds what DJ was
// shown, and reads it back.
func SheetUpdateExecutor(book SheetBook) actions.Executor {
	return func(ctx context.Context, a actions.Action) (string, error) {
		var p sheetUpdatePayload
		if err := json.Unmarshal(a.Payload, &p); err != nil {
			return "", err
		}
		if _, err := settle(ctx, book, &p.sheetPlace); errors.Is(err, errMoved) {
			return movedAnswer(p.sheetPlace), nil
		} else if err != nil {
			return sheetDone(err, p.Email, "changed")
		}
		grid, err := readRows(ctx, book, p.sheetPlace, p.Row)
		if err != nil {
			return sheetDone(err, p.Email, "changed")
		}
		done := true
		for _, c := range p.Cells {
			done = done && holds(cellAt(grid, p.Row, c.Col), c.Value)
		}
		if done {
			return fmt.Sprintf("Row %d of \"%s\" already holds that.", p.Row+1, p.Book), nil
		}
		for col, was := range p.Before {
			if strings.TrimSpace(cellAt(grid, p.Row, col).Shown) != was {
				return fmt.Sprintf("Row %d of \"%s\" changed since I asked you, so I changed nothing. Ask me again and I'll look at it afresh.", p.Row+1, p.Book), nil
			}
		}
		if err := book.Update(ctx, p.Email, p.ID, writesOf(p.sheetPlace, p.Row, p.Cells)); err != nil {
			return sheetDone(err, p.Email, "changed")
		}
		return readBack(ctx, book, p.sheetPlace, p.Row, p.Cells, "Updated")
	}
}

func readBack(ctx context.Context, book SheetBook, p sheetPlace, row int, cells []sheetCell, verb string) (string, error) {
	off, err := checkWritten(ctx, book, p, row, cells)
	if err != nil {
		return fmt.Sprintf("%s row %d of \"%s\", but I could not read it back to check.", verb, row+1, p.Book), nil
	}
	if len(off) > 0 {
		return fmt.Sprintf("I wrote row %d of \"%s\", but reading it back, %s did not hold what I wrote. Look at the sheet.", row+1, p.Book, strings.Join(off, ", ")),
			errors.New("a written cell read back different")
	}
	parts := make([]string, len(cells))
	for i, c := range cells {
		parts[i] = c.Name + " " + c.New
	}
	return fmt.Sprintf("%s row %d of \"%s\" and checked it: %s.", verb, row+1, p.Book, strings.Join(parts, ", ")), nil
}

type sheetAddPayload struct {
	sheetPlace
	Next  int         `json:"next"`
	Cells []sheetCell `json:"cells"`
}

// SheetAddRow adds a row below a table's last one, after DJ's yes.
func SheetAddRow(book SheetBook, accounts GoogleLister, ownJID func(ctx context.Context) (string, error)) agent.Tool {
	return agent.Tool{
		Name:    SheetAddRowKind,
		Groups:  []agent.Group{sheetsGroup},
		Outward: true,
		Description: "Add a row to a table in the owner's Google Sheet, below its last row. It adds nothing by itself: the " +
			"row is shown to them and added only if they reply yes, so call it straight away when they ask to add or note " +
			"something in a sheet, even with one value: columns they said nothing about stay empty, so never ask for them " +
			"first and never fill one with a guess, such as a status or today's date. Give each value in the form its column takes, converting their words yourself (2.5 lakh " +
			"is 250000, today is today's date); never ask them how to write a value. sheet is the " +
			"spreadsheet as they named it (\"job tracker\") or its id; never ask them for an id or exact headers first.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"sheet": {"type": "string", "maxLength": 200},
				"tab": {"type": "string", "maxLength": 100},
				"values": {"type": "array", "minItems": 1, "maxItems": 40, "items": {"type": "object", "properties": {
					"column": {"type": "string", "maxLength": 100}, "value": {"type": "string", "maxLength": 300}},
					"required": ["column", "value"], "additionalProperties": false}},
				"account": {"type": "string"}
			},
			"required": ["sheet", "values"],
			"additionalProperties": false
		}`),
		Untrusted: true,
		Propose: func(ctx context.Context, raw json.RawMessage) (actions.Proposal, error) {
			var args struct {
				Sheet   string          `json:"sheet"`
				Tab     string          `json:"tab"`
				Values  []sheetValueArg `json:"values"`
				Account string          `json:"account"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return actions.Proposal{}, err
			}
			agent.NotePrivate(ctx)
			o, err := open(ctx, book, accounts, args.Account, args.Sheet, args.Tab)
			if err != nil {
				return actions.Proposal{}, err
			}
			if o.table.More {
				return actions.Proposal{}, agent.Problemf("that tab has more rows than Kaya reads (%d), so its last row is not known; tell them", maxSheetRows)
			}
			if o.table.Totals >= 0 {
				return actions.Proposal{}, agent.Problemf("the table ends in a totals row (row %d); a row added below it would be left out of the totals. Tell them to add it above the totals row themselves, or to move the totals", o.table.Totals+1)
			}
			cells, err := cellsFor(ctx, o.table, o.table.Below, args.Values)
			if err != nil {
				return actions.Proposal{}, err
			}
			var filled []sheetCell
			for _, c := range cells {
				if c.Value.Kind != "" {
					filled = append(filled, c)
				}
			}
			if len(filled) == 0 {
				return actions.Proposal{}, agent.Problemf("the row would be empty; give at least one value")
			}
			p := sheetAddPayload{sheetPlace: placeOf(o), Next: o.table.Next, Cells: filled}
			var b strings.Builder
			fmt.Fprintf(&b, "Add a row to your Google Sheet \"%s\", tab \"%s\" (it becomes row %d):", asked(o.file.Name), asked(o.table.Tab.Title), o.table.Next+1)
			for _, c := range filled {
				fmt.Fprintf(&b, "\n%s: %s", c.Name, asked(c.New))
			}
			return sheetProposal(ctx, ownJID, SheetAddRowKind, b.String(), p)
		},
	}
}

// SheetAddRowExecutor adds the row of a confirmed action below the table's last row as it is
// now, once: a row that already holds exactly these values is taken as this one, added before.
func SheetAddRowExecutor(book SheetBook) actions.Executor {
	return func(ctx context.Context, a actions.Action) (string, error) {
		var p sheetAddPayload
		if err := json.Unmarshal(a.Payload, &p); err != nil {
			return "", err
		}
		current, err := settle(ctx, book, &p.sheetPlace)
		if errors.Is(err, errMoved) {
			return movedAnswer(p.sheetPlace), nil
		}
		if err != nil {
			return sheetDone(err, p.Email, "added")
		}
		rows := min(max(current.Rows, 1), maxSheetRows)
		grid, err := book.Cells(ctx, p.Email, p.ID, p.Tab, rows, p.Cols)
		if err != nil {
			return sheetDone(err, p.Email, "added")
		}
		table, err := sheets.Detect(current, grid, rows)
		if err != nil || table.Header != p.Header || table.More || table.Totals >= 0 {
			return movedAnswer(p.sheetPlace), nil
		}
		// Only a row added since DJ was asked can be this one, run before: an earlier row that
		// holds the same values is another entry.
		for _, r := range table.Rows {
			if r.Index < p.Next {
				continue
			}
			same := true
			for _, c := range p.Cells {
				same = same && holds(r.Cell(c.Col), c.Value)
			}
			if same {
				return fmt.Sprintf("Row %d of \"%s\" already holds that row.", r.Number(), p.Book), nil
			}
		}
		at := table.Next
		var requests []any
		if at >= current.Rows {
			requests = append(requests, map[string]any{"appendDimension": map[string]any{"sheetId": p.TabID, "dimension": "ROWS", "length": at - current.Rows + 1}})
		}
		for _, w := range writesOf(p.sheetPlace, at, p.Cells) {
			requests = append(requests, google.UpdateRequest(w))
		}
		if _, err := book.Batch(ctx, p.Email, p.ID, requests); err != nil {
			return sheetDone(err, p.Email, "added")
		}
		return readBack(ctx, book, p.sheetPlace, at, p.Cells, "Added")
	}
}
