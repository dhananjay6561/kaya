package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/dhananjay6561/kaya/core/internal/actions"
	"github.com/dhananjay6561/kaya/core/internal/agent"
	"github.com/dhananjay6561/kaya/core/internal/google"
	"github.com/dhananjay6561/kaya/core/internal/sheets"
	"github.com/dhananjay6561/kaya/core/internal/text"
)

// header and band colours of a styled table: a deep header with white words, light bands.
var (
	headerColour = map[string]float64{"red": 0.13, "green": 0.33, "blue": 0.55}
	bandColour   = map[string]float64{"red": 0.93, "green": 0.96, "blue": 0.99}
	white        = map[string]float64{"red": 1, "green": 1, "blue": 1}
)

func gridRange(tab int64, rowFrom, rowTo, colFrom, colTo int) map[string]any {
	return map[string]any{"sheetId": tab, "startRowIndex": rowFrom, "endRowIndex": rowTo, "startColumnIndex": colFrom, "endColumnIndex": colTo}
}

// styleRequests make a table at rows header..end (end not in it) of cols columns look like one:
// a bold, coloured, frozen header, alternate bands when there are none yet, a filter, and
// columns sized to what they hold.
func styleRequests(tab int64, header, end, cols int, banded bool) []any {
	end = max(end, header+2)
	out := []any{
		map[string]any{"repeatCell": map[string]any{
			"range": gridRange(tab, header, header+1, 0, cols),
			"cell": map[string]any{"userEnteredFormat": map[string]any{
				"backgroundColor": headerColour, "textFormat": map[string]any{"bold": true, "foregroundColor": white},
				"verticalAlignment": "MIDDLE", "wrapStrategy": "WRAP",
			}},
			"fields": "userEnteredFormat(backgroundColor,textFormat,verticalAlignment,wrapStrategy)",
		}},
		map[string]any{"updateSheetProperties": map[string]any{
			"properties": map[string]any{"sheetId": tab, "gridProperties": map[string]any{"frozenRowCount": header + 1}},
			"fields":     "gridProperties.frozenRowCount",
		}},
		map[string]any{"setBasicFilter": map[string]any{"filter": map[string]any{"range": gridRange(tab, header, end, 0, cols)}}},
		map[string]any{"autoResizeDimensions": map[string]any{"dimensions": map[string]any{"sheetId": tab, "dimension": "COLUMNS", "startIndex": 0, "endIndex": cols}}},
	}
	if !banded {
		out = append(out, map[string]any{"addBanding": map[string]any{"bandedRange": map[string]any{
			"range":         gridRange(tab, header+1, end, 0, cols),
			"rowProperties": map[string]any{"firstBandColor": white, "secondBandColor": bandColour},
		}}})
	}
	return out
}

// columnFormat is the number format a new column of kind gets.
func columnFormat(kind string) (string, string) {
	switch kind {
	case sheets.Date:
		return "DATE", "d mmm yyyy"
	case sheets.DateTime:
		return "DATE_TIME", "d mmm yyyy h:mm am/pm"
	case sheets.Time:
		return "TIME", "h:mm am/pm"
	case sheets.Currency:
		return "CURRENCY", "[$₹]#,##,##0.00"
	case sheets.Percent:
		return "PERCENT", "0.0%"
	case sheets.Number:
		return "NUMBER", "#,##0.##"
	}
	return "", ""
}

type newColumn struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Options []string `json:"options,omitempty"`
}

type sheetCreatePayload struct {
	Email   string        `json:"email"`
	Title   string        `json:"title"`
	Tab     string        `json:"tab"`
	Columns []newColumn   `json:"columns"`
	Rows    [][]sheetCell `json:"rows"`
}

var newKinds = map[string]string{
	"text": sheets.Text, "number": sheets.Number, "amount": sheets.Currency, "percent": sheets.Percent, "date": sheets.Date,
	"datetime": sheets.DateTime, "time": sheets.Time, "checkbox": sheets.Checkbox, "dropdown": sheets.Dropdown,
}

// SheetCreate makes a new spreadsheet with a styled table, after DJ's yes.
func SheetCreate(accounts GoogleLister, ownJID func(ctx context.Context) (string, error)) agent.Tool {
	return agent.Tool{
		Name:    SheetCreateKind,
		Outward: true,
		Description: "Make a new Google Sheet in the owner's Drive holding a table: named columns, each of a kind (text, " +
			"number, amount, percent, date, datetime, time, checkbox, or dropdown with its options), and any rows to start " +
			"with, each value in the form its kind takes (dates YYYY-MM-DD, checkboxes true or false, numbers digits). The " +
			"header is styled and frozen, rows banded, a filter set. It makes nothing by itself: they are shown what it " +
			"makes and it is made only after their yes, so call it straight away when they ask for a new sheet or tracker.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"title": {"type": "string", "minLength": 1, "maxLength": 120},
				"tab": {"type": "string", "maxLength": 80, "description": "The first tab's name; empty means Sheet1."},
				"columns": {"type": "array", "minItems": 1, "maxItems": 30, "items": {"type": "object", "properties": {
					"name": {"type": "string", "minLength": 1, "maxLength": 80},
					"kind": {"type": "string", "enum": ["text", "number", "amount", "percent", "date", "datetime", "time", "checkbox", "dropdown"]},
					"options": {"type": "array", "maxItems": 30, "items": {"type": "string", "maxLength": 60}}},
					"required": ["name", "kind"], "additionalProperties": false}},
				"rows": {"type": "array", "maxItems": 200, "items": {"type": "array", "maxItems": 30, "items": {"type": "string", "maxLength": 1000}}},
				"account": {"type": "string"}
			},
			"required": ["title", "columns"],
			"additionalProperties": false
		}`),
		Grounded: []string{"title"},
		Propose: func(ctx context.Context, raw json.RawMessage) (actions.Proposal, error) {
			var args struct {
				Title   string      `json:"title"`
				Tab     string      `json:"tab"`
				Columns []newColumn `json:"columns"`
				Rows    [][]string  `json:"rows"`
				Account string      `json:"account"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return actions.Proposal{}, err
			}
			acc, err := googleAccount(ctx, accounts, args.Account, google.ScopeDriveFile, "drive")
			if err != nil {
				return actions.Proposal{}, err
			}
			if !acc.Has(google.ScopeSheets) {
				return actions.Proposal{}, googleAccess(acc.Email, "sheets")
			}
			p := sheetCreatePayload{Email: acc.Email, Title: text.Clip(unformatted(plain(args.Title)), 120), Tab: cmpOr(text.Clip(unformatted(plain(args.Tab)), 80), "Sheet1")}
			if p.Title == "" {
				return actions.Proposal{}, agent.Problemf("the sheet needs a name")
			}
			cols := make([]sheets.Column, len(args.Columns))
			seen := map[string]bool{}
			for i, c := range args.Columns {
				name := text.Clip(unformatted(plain(c.Name)), 80)
				if name == "" || seen[strings.ToLower(name)] {
					return actions.Proposal{}, agent.Problemf("every column needs its own name")
				}
				seen[strings.ToLower(name)] = true
				nc := newColumn{Name: name, Kind: c.Kind}
				if c.Kind == "dropdown" {
					for _, o := range c.Options {
						if o = text.Clip(unformatted(plain(o)), 60); o != "" {
							nc.Options = append(nc.Options, o)
						}
					}
					if len(nc.Options) < 2 {
						return actions.Proposal{}, agent.Problemf("the dropdown %s needs at least two options", name)
					}
				}
				p.Columns = append(p.Columns, nc)
				kind, ok := newKinds[c.Kind]
				if !ok {
					return actions.Proposal{}, agent.Problemf("%q is not a kind of column", c.Kind)
				}
				fmtType, pattern := columnFormat(kind)
				cols[i] = sheets.Column{Index: i, Name: name, Kind: kind, Options: nc.Options, FormatType: fmtType, Pattern: pattern}
				if agent.ReadOthers(ctx) {
					if word := agent.NotOwnerWord(ctx, name+" "+strings.Join(nc.Options, " ")); word != "" {
						return actions.Proposal{}, agent.Problemf("%q is not a word they wrote; name the columns in their own words", word)
					}
				}
			}
			for r, row := range args.Rows {
				if len(row) > len(cols) {
					return actions.Proposal{}, agent.Problemf("row %d has more values than there are columns", r+1)
				}
				var cells []sheetCell
				for i, v := range row {
					typed, err := sheets.Prepare(cols[i], v)
					var problem *sheets.Problem
					if errors.As(err, &problem) {
						return actions.Proposal{}, agent.Problemf("row %d: %s", r+1, problem.Message)
					}
					if err != nil {
						return actions.Proposal{}, err
					}
					if err := grounded(ctx, cols[i], v); err != nil {
						return actions.Proposal{}, err
					}
					cells = append(cells, sheetCell{Col: i, Name: cols[i].Name, Value: typed.Value, FormatType: typed.FormatType, FormatPattern: typed.FormatPattern, New: typed.Shown})
				}
				p.Rows = append(p.Rows, cells)
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Make a new Google Sheet \"%s\" in your Drive (%s), tab \"%s\", with columns:", p.Title, acc.Email, p.Tab)
			for _, c := range p.Columns {
				line := "\n- " + c.Name + " (" + c.Kind
				if len(c.Options) > 0 {
					line += ": " + strings.Join(c.Options, ", ")
				}
				b.WriteString(line + ")")
			}
			if len(p.Rows) > 0 {
				fmt.Fprintf(&b, "\nand %d rows to start with", len(p.Rows))
				for _, row := range p.Rows[:min(len(p.Rows), 3)] {
					parts := make([]string, len(row))
					for i, c := range row {
						parts[i] = asked(c.New)
					}
					b.WriteString("\n  " + strings.Join(parts, " | "))
				}
				if len(p.Rows) > 3 {
					fmt.Fprintf(&b, "\n  … and %d more", len(p.Rows)-3)
				}
			}
			return sheetProposal(ctx, ownJID, SheetCreateKind, b.String(), p)
		},
	}
}

// SheetCreateExecutor makes the spreadsheet of a confirmed action, once however often it runs,
// lays out its table and sends DJ its link as a message of its own.
func SheetCreateExecutor(book SheetBook, send Teller) actions.Executor {
	return func(ctx context.Context, a actions.Action) (string, error) {
		var p sheetCreatePayload
		if err := json.Unmarshal(a.Payload, &p); err != nil {
			return "", err
		}
		file, err := book.Create(ctx, p.Email, a.ID, p.Title)
		if err != nil {
			return sheetDone(err, p.Email, "made")
		}
		b, err := book.Book(ctx, p.Email, file.ID)
		if err != nil || len(b.Tabs) == 0 {
			if err == nil {
				err = errors.New("the new sheet has no tab")
			}
			return sheetDone(err, p.Email, "laid out")
		}
		first := b.Tabs[0]
		cols, end := len(p.Columns), len(p.Rows)+1
		requests := []any{map[string]any{"updateSheetProperties": map[string]any{
			"properties": map[string]any{"sheetId": first.ID, "title": p.Tab}, "fields": "title",
		}}}
		for i, c := range p.Columns {
			requests = append(requests, google.UpdateRequest(google.CellWrite{Tab: first.ID, Row: 0, Col: i, Value: google.String(c.Name)}))
			body := gridRange(first.ID, 1, 1000, i, i+1)
			kind := newKinds[c.Kind]
			if fmtType, pattern := columnFormat(kind); fmtType != "" {
				requests = append(requests, map[string]any{"repeatCell": map[string]any{
					"range":  body,
					"cell":   map[string]any{"userEnteredFormat": map[string]any{"numberFormat": map[string]any{"type": fmtType, "pattern": pattern}}},
					"fields": "userEnteredFormat.numberFormat",
				}})
			}
			switch kind {
			case sheets.Dropdown:
				values := make([]any, len(c.Options))
				for j, o := range c.Options {
					values[j] = map[string]any{"userEnteredValue": o}
				}
				requests = append(requests, map[string]any{"setDataValidation": map[string]any{"range": body, "rule": map[string]any{
					"condition": map[string]any{"type": "ONE_OF_LIST", "values": values}, "strict": true, "showCustomUi": true,
				}}})
			case sheets.Checkbox:
				requests = append(requests, map[string]any{"setDataValidation": map[string]any{"range": body, "rule": map[string]any{
					"condition": map[string]any{"type": "BOOLEAN"}, "strict": true,
				}}})
			}
		}
		for r, row := range p.Rows {
			for _, c := range row {
				if c.Value.Kind != "" {
					requests = append(requests, google.UpdateRequest(google.CellWrite{Tab: first.ID, Row: r + 1, Col: c.Col, Value: c.Value, FormatType: c.FormatType, FormatPattern: c.FormatPattern}))
				}
			}
		}
		requests = append(requests, styleRequests(first.ID, 0, end, cols, first.Banded)...)
		if _, err := book.Batch(ctx, p.Email, file.ID, requests); err != nil {
			return sheetDone(err, p.Email, "laid out")
		}
		grid, err := book.Cells(ctx, p.Email, file.ID, p.Tab, end, cols)
		checked := err == nil
		for r, row := range p.Rows {
			for _, c := range row {
				checked = checked && holds(cellAt(grid, r+1, c.Col), c.Value)
			}
		}
		for i, c := range p.Columns {
			checked = checked && holds(cellAt(grid, 0, i), google.String(c.Name))
		}
		out := fmt.Sprintf("Made \"%s\" with %d columns and %d rows", p.Title, cols, len(p.Rows))
		if checked {
			out += ", and checked every cell"
		} else {
			out += "; I could not check every cell, so look it over"
		}
		return out + ". " + sheetLinked(ctx, send, "sheet:"+a.ID, file.ID), nil
	}
}

func sheetLinked(ctx context.Context, send Teller, key, id string) string {
	if !google.ValidSpreadsheetID(id) || send(ctx, key, google.SpreadsheetLink(id)) != nil {
		return "I could not send you its link; you will find it in your Drive."
	}
	return "I sent its link as a separate message."
}

type sheetStylePayload struct {
	sheetPlace
	Header int `json:"header"`
	End    int `json:"end"`
	Width  int `json:"width"`
}

// SheetStyle makes a tab's table look like one, after DJ's yes.
func SheetStyle(book SheetBook, accounts GoogleLister, ownJID func(ctx context.Context) (string, error)) agent.Tool {
	return agent.Tool{
		Name:    SheetStyleKind,
		Outward: true,
		Description: "Make a table in the owner's Google Sheet look like a proper table: a bold coloured header that stays " +
			"in view, alternate row bands, a filter on every column and columns sized to fit. Values are not touched. It " +
			"is done only after their yes.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {"sheet": {"type": "string", "maxLength": 200}, "tab": {"type": "string", "maxLength": 100}, "account": {"type": "string"}},
			"required": ["sheet"],
			"additionalProperties": false
		}`),
		Untrusted: true,
		Propose: func(ctx context.Context, raw json.RawMessage) (actions.Proposal, error) {
			var args struct{ Sheet, Tab, Account string }
			if err := json.Unmarshal(raw, &args); err != nil {
				return actions.Proposal{}, err
			}
			agent.NotePrivate(ctx)
			o, err := open(ctx, book, accounts, args.Account, args.Sheet, args.Tab)
			if err != nil {
				return actions.Proposal{}, err
			}
			p := sheetStylePayload{sheetPlace: placeOf(o), Header: o.table.Header, End: o.table.Next, Width: len(o.table.Columns)}
			summary := fmt.Sprintf("Style the table in your Google Sheet \"%s\", tab \"%s\" (rows %d to %d, columns %s to %s): bold coloured "+
				"header kept in view, alternate row bands, a filter, columns sized to fit. No value changes.",
				asked(o.file.Name), asked(o.table.Tab.Title), o.table.Header+1, max(o.table.Next, o.table.Header+1), o.table.Columns[0].Letter, o.table.Columns[len(o.table.Columns)-1].Letter)
			return sheetProposal(ctx, ownJID, SheetStyleKind, summary, p)
		},
	}
}

// SheetStyleExecutor styles the table of a confirmed action.
func SheetStyleExecutor(book SheetBook) actions.Executor {
	return func(ctx context.Context, a actions.Action) (string, error) {
		var p sheetStylePayload
		if err := json.Unmarshal(a.Payload, &p); err != nil {
			return "", err
		}
		b, err := book.Book(ctx, p.Email, p.ID)
		if err != nil {
			return sheetDone(err, p.Email, "styled")
		}
		banded := false
		found := false
		for _, t := range b.Tabs {
			if t.ID == p.TabID {
				banded, found = t.Banded, true
			}
		}
		if !found {
			return "The tab \"" + p.Tab + "\" is not in \"" + p.Book + "\" any more, so I changed nothing.", nil
		}
		if _, err := book.Batch(ctx, p.Email, p.ID, styleRequests(p.TabID, p.Header, p.End, p.Width, banded)); err != nil {
			return sheetDone(err, p.Email, "styled")
		}
		return fmt.Sprintf("Styled the table in \"%s\", tab \"%s\".", p.Book, p.Tab), nil
	}
}

var chartKinds = map[string]string{"column": "COLUMN", "bar": "BAR", "line": "LINE", "area": "AREA", "scatter": "SCATTER", "pie": "PIE"}

// chartRequest is a chart of kind over a domain column and series columns at rows from..to (to
// not in it, the header row first), on tab at, or on a tab of its own when at is -1.
func chartRequest(title, kind string, src int64, from, to, domain int, series []int, at int64, anchorCol int) map[string]any {
	if kind == "PIE" {
		// A pie has no header count: its ranges start below the header, or the header would be a slice.
		from++
	}
	source := func(col int) map[string]any {
		return map[string]any{"sourceRange": map[string]any{"sources": []any{gridRange(src, from, to, col, col+1)}}}
	}
	spec := map[string]any{"title": title}
	if kind == "PIE" {
		spec["pieChart"] = map[string]any{"legendPosition": "RIGHT_LEGEND", "domain": source(domain), "series": source(series[0])}
	} else {
		var ss []any
		for _, s := range series {
			ss = append(ss, map[string]any{"series": source(s), "targetAxis": "LEFT_AXIS"})
		}
		spec["basicChart"] = map[string]any{
			"chartType": kind, "legendPosition": "BOTTOM_LEGEND", "headerCount": 1,
			"domains": []any{map[string]any{"domain": source(domain)}}, "series": ss,
		}
	}
	position := map[string]any{"newSheet": true}
	if at >= 0 {
		position = map[string]any{"overlayPosition": map[string]any{
			"anchorCell":  map[string]any{"sheetId": at, "rowIndex": 0, "columnIndex": anchorCol},
			"widthPixels": 640, "heightPixels": 380,
		}}
	}
	return map[string]any{"addChart": map[string]any{"chart": map[string]any{"spec": spec, "position": position}}}
}

// hasChart says whether a chart titled title is already in the spreadsheet.
func hasChart(b google.Book, title string) bool {
	for _, t := range b.Tabs {
		for _, c := range t.Charts {
			if strings.EqualFold(strings.TrimSpace(c), strings.TrimSpace(title)) {
				return true
			}
		}
	}
	return false
}

type sheetChartPayload struct {
	sheetPlace
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	Header int    `json:"header"`
	End    int    `json:"end"`
	Domain int    `json:"domain"`
	Series []int  `json:"series"`
}

// SheetChart adds a chart of a table's own columns, after DJ's yes.
func SheetChart(book SheetBook, accounts GoogleLister, ownJID func(ctx context.Context) (string, error)) agent.Tool {
	return agent.Tool{
		Name:    SheetChartKind,
		Outward: true,
		Description: "Add a chart, on a tab of its own, of a table's columns as they are: x is the column along the bottom " +
			"(or the slices of a pie), y the number columns plotted (one for a pie). For counts or totals per value (how " +
			"many per status, spend per category) use sheet_summary instead, which can chart them. Done only after their yes.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"sheet": {"type": "string", "maxLength": 200}, "tab": {"type": "string", "maxLength": 100},
				"kind": {"type": "string", "enum": ["column", "bar", "line", "area", "scatter", "pie"]},
				"x": {"type": "string", "maxLength": 100}, "y": {"type": "array", "minItems": 1, "maxItems": 6, "items": {"type": "string", "maxLength": 100}},
				"title": {"type": "string", "minLength": 1, "maxLength": 100}, "account": {"type": "string"}
			},
			"required": ["sheet", "kind", "x", "y", "title"],
			"additionalProperties": false
		}`),
		Untrusted: true,
		Grounded:  []string{"title"},
		Propose: func(ctx context.Context, raw json.RawMessage) (actions.Proposal, error) {
			var args struct {
				Sheet, Tab, Kind, X, Title, Account string
				Y                                   []string
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return actions.Proposal{}, err
			}
			agent.NotePrivate(ctx)
			o, err := open(ctx, book, accounts, args.Account, args.Sheet, args.Tab)
			if err != nil {
				return actions.Proposal{}, err
			}
			x, ok := o.table.Column(args.X)
			if !ok {
				return actions.Proposal{}, agent.Problemf("%q is not a column of it; its columns are %s", args.X, strings.Join(o.table.Names(), ", "))
			}
			var series []int
			var names []string
			for _, y := range args.Y {
				c, ok := o.table.Column(y)
				if !ok {
					return actions.Proposal{}, agent.Problemf("%q is not a column of it; its columns are %s", y, strings.Join(o.table.Names(), ", "))
				}
				if c.Kind != sheets.Number && c.Kind != sheets.Currency && c.Kind != sheets.Percent && c.Kind != sheets.Formula {
					return actions.Proposal{}, agent.Problemf("%s holds %s, not numbers, so it cannot be plotted; to count rows per value use sheet_summary", c.Name, c.Kind)
				}
				series, names = append(series, c.Index), append(names, c.Name)
			}
			kind := chartKinds[args.Kind]
			if kind == "PIE" && len(series) != 1 {
				return actions.Proposal{}, agent.Problemf("a pie chart shows one column of numbers")
			}
			if len(o.table.Rows) == 0 {
				return actions.Proposal{}, agent.Problemf("the table has no rows to chart")
			}
			title := text.Clip(unformatted(plain(args.Title)), 100)
			p := sheetChartPayload{sheetPlace: placeOf(o), Title: title, Kind: kind, Header: o.table.Header, End: o.table.Next, Domain: x.Index, Series: series}
			summary := fmt.Sprintf("Add a %s chart \"%s\" to your Google Sheet \"%s\", on a tab of its own: %s by %s, rows %d to %d of tab \"%s\".",
				args.Kind, title, asked(o.file.Name), strings.Join(names, ", "), x.Name, o.table.Header+2, o.table.Next, asked(o.table.Tab.Title))
			return sheetProposal(ctx, ownJID, SheetChartKind, summary, p)
		},
	}
}

// SheetChartExecutor adds the chart of a confirmed action, once.
func SheetChartExecutor(book SheetBook) actions.Executor {
	return func(ctx context.Context, a actions.Action) (string, error) {
		var p sheetChartPayload
		if err := json.Unmarshal(a.Payload, &p); err != nil {
			return "", err
		}
		b, err := book.Book(ctx, p.Email, p.ID)
		if err != nil {
			return sheetDone(err, p.Email, "added")
		}
		if hasChart(b, p.Title) {
			return "\"" + p.Book + "\" already has the chart \"" + p.Title + "\".", nil
		}
		if _, err := book.Batch(ctx, p.Email, p.ID, []any{chartRequest(p.Title, p.Kind, p.TabID, p.Header, p.End, p.Domain, p.Series, -1, 0)}); err != nil {
			return sheetDone(err, p.Email, "added")
		}
		return "Added the chart \"" + p.Title + "\" to \"" + p.Book + "\", on a tab of its own.", nil
	}
}

type sheetSummaryPayload struct {
	sheetPlace
	Title  string `json:"title"`
	By     int    `json:"by"`
	ByName string `json:"by_name"`
	Sum    int    `json:"sum"`
	Label  string `json:"label"`
	First  int    `json:"first"`
	Chart  string `json:"chart,omitempty"`
}

// summaryTitle is the tab a summary goes on.
func summaryTitle(by string) string { return text.Clip("Summary by "+by, 90) }

// summaryFormulas are the two formulas of a summary: the values of column by below the header,
// each once and sorted, and next to each how many rows hold it or the total of column sum in
// them. They read whole columns, so rows added later are counted too.
func summaryFormulas(tab string, first, by, sum int) (string, string) {
	quoted := "'" + strings.ReplaceAll(tab, "'", "''") + "'!"
	col := func(c int) string {
		return quoted + google.ColumnName(c) + fmt.Sprint(first+1) + ":" + google.ColumnName(c)
	}
	keys := fmt.Sprintf("=SORT(UNIQUE(FILTER(%s, %s<>\"\")))", col(by), col(by))
	if sum < 0 {
		return keys, fmt.Sprintf("=ARRAYFORMULA(IF(A2:A=\"\",, COUNTIF(%s, A2:A)))", col(by))
	}
	return keys, fmt.Sprintf("=ARRAYFORMULA(IF(A2:A=\"\",, SUMIF(%s, A2:A, %s)))", col(by), col(sum))
}

// SheetSummary adds a live summary of a table, counts or totals per value, on a tab of its own,
// and a chart of it if asked, after DJ's yes.
func SheetSummary(book SheetBook, accounts GoogleLister, ownJID func(ctx context.Context) (string, error)) agent.Tool {
	return agent.Tool{
		Name:    SheetSummaryKind,
		Outward: true,
		Description: "Add a summary of a table to the owner's Google Sheet, on a tab of its own: each value of column by " +
			"once, with how many rows hold it, or with the total of the number column sum in those rows. It is made of " +
			"formulas, so it stays right as the table changes. chart adds a chart of it (pie, column or bar). Done only " +
			"after their yes. Use it for questions like how many per status, or spend per category, as a chart or table.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"sheet": {"type": "string", "maxLength": 200}, "tab": {"type": "string", "maxLength": 100},
				"by": {"type": "string", "maxLength": 100, "description": "The column whose values are counted or totalled."},
				"sum": {"type": "string", "maxLength": 100, "description": "A number column to total per value; leave it to count rows."},
				"chart": {"type": "string", "enum": ["", "pie", "column", "bar"]}, "account": {"type": "string"}
			},
			"required": ["sheet", "by"],
			"additionalProperties": false
		}`),
		Untrusted: true,
		Propose: func(ctx context.Context, raw json.RawMessage) (actions.Proposal, error) {
			var args struct{ Sheet, Tab, By, Sum, Chart, Account string }
			if err := json.Unmarshal(raw, &args); err != nil {
				return actions.Proposal{}, err
			}
			agent.NotePrivate(ctx)
			o, err := open(ctx, book, accounts, args.Account, args.Sheet, args.Tab)
			if err != nil {
				return actions.Proposal{}, err
			}
			by, ok := o.table.Column(args.By)
			if !ok {
				return actions.Proposal{}, agent.Problemf("%q is not a column of it; its columns are %s", args.By, strings.Join(o.table.Names(), ", "))
			}
			p := sheetSummaryPayload{sheetPlace: placeOf(o), By: by.Index, ByName: by.Name, Sum: -1, Label: "Rows", First: o.table.Header + 1, Chart: chartKinds[args.Chart]}
			what := "how many rows hold each " + by.Name
			if strings.TrimSpace(args.Sum) != "" {
				sum, ok := o.table.Column(args.Sum)
				if !ok {
					return actions.Proposal{}, agent.Problemf("%q is not a column of it; its columns are %s", args.Sum, strings.Join(o.table.Names(), ", "))
				}
				if sum.Kind != sheets.Number && sum.Kind != sheets.Currency && sum.Kind != sheets.Percent && sum.Kind != sheets.Formula {
					return actions.Proposal{}, agent.Problemf("%s does not hold numbers, so it cannot be totalled", sum.Name)
				}
				p.Sum, p.Label = sum.Index, "Total "+sum.Name
				what = "the total of " + sum.Name + " for each " + by.Name
			}
			p.Title = summaryTitle(by.Name)
			summary := fmt.Sprintf("Add a summary to your Google Sheet \"%s\", on a tab \"%s\": %s in tab \"%s\", kept up to date by formulas",
				asked(o.file.Name), p.Title, what, asked(o.table.Tab.Title))
			if p.Chart != "" {
				summary += ", with a " + args.Chart + " chart of it"
			}
			return sheetProposal(ctx, ownJID, SheetSummaryKind, summary+".", p)
		},
	}
}

// SheetSummaryExecutor writes the summary of a confirmed action on its own tab, made anew if it
// is there already, reads back what it worked out and charts it once if asked.
func SheetSummaryExecutor(book SheetBook) actions.Executor {
	return func(ctx context.Context, a actions.Action) (string, error) {
		var p sheetSummaryPayload
		if err := json.Unmarshal(a.Payload, &p); err != nil {
			return "", err
		}
		b, err := book.Book(ctx, p.Email, p.ID)
		if err != nil {
			return sheetDone(err, p.Email, "added")
		}
		var source, target *google.Tab
		for i := range b.Tabs {
			switch {
			case b.Tabs[i].ID == p.TabID:
				source = &b.Tabs[i]
			case strings.EqualFold(b.Tabs[i].Title, p.Title):
				target = &b.Tabs[i]
			}
		}
		if source == nil {
			return "The tab \"" + p.Tab + "\" is not in \"" + p.Book + "\" any more, so I added nothing.", nil
		}
		var tabID int64
		if target != nil {
			tabID = target.ID
		} else {
			replies, err := book.Batch(ctx, p.Email, p.ID, []any{map[string]any{"addSheet": map[string]any{"properties": map[string]any{"title": p.Title}}}})
			if err != nil {
				return sheetDone(err, p.Email, "added")
			}
			var reply struct {
				AddSheet struct {
					Properties struct {
						ID int64 `json:"sheetId"`
					} `json:"properties"`
				} `json:"addSheet"`
			}
			if len(replies) == 0 || json.Unmarshal(replies[0], &reply) != nil {
				return sheetDone(errors.New("google did not say which tab it added"), p.Email, "added")
			}
			tabID = reply.AddSheet.Properties.ID
		}
		keys, values := summaryFormulas(source.Title, p.First, p.By, p.Sum)
		requests := []any{
			map[string]any{"updateCells": map[string]any{"range": gridRange(tabID, 0, 1000, 0, 2), "fields": "userEnteredValue"}},
			google.UpdateRequest(google.CellWrite{Tab: tabID, Row: 0, Col: 0, Value: google.String(p.ByName)}),
			google.UpdateRequest(google.CellWrite{Tab: tabID, Row: 0, Col: 1, Value: google.String(p.Label)}),
			google.UpdateRequest(google.CellWrite{Tab: tabID, Row: 1, Col: 0, Value: google.Formula(keys)}),
			google.UpdateRequest(google.CellWrite{Tab: tabID, Row: 1, Col: 1, Value: google.Formula(values)}),
		}
		requests = append(requests, styleRequests(tabID, 0, 2, 2, target != nil && target.Banded)[:2]...)
		if _, err := book.Batch(ctx, p.Email, p.ID, requests); err != nil {
			return sheetDone(err, p.Email, "added")
		}
		grid, err := book.Cells(ctx, p.Email, p.ID, p.Title, 200, 2)
		if err != nil {
			return "Added the summary on tab \"" + p.Title + "\" of \"" + p.Book + "\", but I could not read it back to check.", nil
		}
		var lines []string
		n := 0
		for r := 1; r < len(grid); r++ {
			k, v := strings.TrimSpace(cellAt(grid, r, 0).Shown), strings.TrimSpace(cellAt(grid, r, 1).Shown)
			if k == "" {
				break
			}
			if cellAt(grid, r, 1).Error || cellAt(grid, r, 0).Error {
				return "The summary on tab \"" + p.Title + "\" shows an error; look at it.", errors.New("a summary formula failed")
			}
			n++
			if len(lines) < 12 {
				lines = append(lines, k+" "+v)
			}
		}
		out := fmt.Sprintf("Added the summary on tab \"%s\" of \"%s\": %s.", p.Title, p.Book, cmpOr(strings.Join(lines, ", "), "nothing to count yet"))
		if p.Chart != "" && n > 0 {
			chartTitle := p.Label + " by " + p.ByName
			fresh, err := book.Book(ctx, p.Email, p.ID)
			if err == nil && !hasChart(fresh, chartTitle) {
				_, err = book.Batch(ctx, p.Email, p.ID, []any{chartRequest(chartTitle, p.Chart, tabID, 0, n+1, 0, []int{1}, tabID, 3)})
			}
			if err != nil {
				return out + " The chart could not be added.", err
			}
			out += " Charted it beside the summary."
		}
		return out, nil
	}
}
