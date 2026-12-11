package google

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Sheets scopes: every spreadsheet of the account, read and write (DJ's call for 8.6), and the
// names of his Drive files, so a sheet is found by its name. The second cannot open any file.
const (
	ScopeSheets    = "https://www.googleapis.com/auth/spreadsheets"
	ScopeDriveMeta = "https://www.googleapis.com/auth/drive.metadata.readonly"
)

// SheetsURL is where the Sheets API is.
const SheetsURL = "https://sheets.googleapis.com"

// SpreadsheetMIME is a Google Sheets file's type in Drive.
const SpreadsheetMIME = "application/vnd.google-apps.spreadsheet"

// sheetsLimit is the most of a Sheets answer read: the cells of a big tracker with their formats.
const sheetsLimit = 24 << 20

// Sheets reads and changes DJ's spreadsheets.
type Sheets struct {
	Tokens TokenSource
	// BaseURL is the Sheets API's address and DriveBase Drive's; empty means SheetsURL and DriveURL.
	BaseURL   string
	DriveBase string
	// HTTP is the client used; nil means one with a 30 second timeout.
	HTTP *http.Client
}

func (s *Sheets) api() api {
	client := s.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return api{tokens: s.Tokens, http: client, name: "sheets", limit: sheetsLimit}
}

func (s *Sheets) sheets() string {
	return cmp.Or(strings.TrimRight(s.BaseURL, "/"), SheetsURL) + "/v4/spreadsheets"
}

func (s *Sheets) drive() string {
	return cmp.Or(strings.TrimRight(s.DriveBase, "/"), DriveURL) + "/drive/v3/files"
}

var spreadsheetIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{20,100}$`)

// ValidSpreadsheetID says whether id looks like a spreadsheet's.
func ValidSpreadsheetID(id string) bool { return spreadsheetIDRe.MatchString(id) }

// SpreadsheetLink is where a spreadsheet opens, built from a checked id.
func SpreadsheetLink(id string) string {
	return "https://docs.google.com/spreadsheets/d/" + id + "/edit"
}

// SpreadsheetFile is a spreadsheet in Drive.
type SpreadsheetFile struct {
	ID       string
	Name     string
	Modified time.Time
	// Mine is true when the account owns it; Owner names the owner otherwise.
	Mine  bool
	Owner string
}

type spreadsheetFileJSON struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Modified string `json:"modifiedTime"`
	Owners   []struct {
		Email string `json:"emailAddress"`
		Me    bool   `json:"me"`
	} `json:"owners"`
}

func (j spreadsheetFileJSON) file() SpreadsheetFile {
	f := SpreadsheetFile{ID: j.ID, Name: j.Name}
	f.Modified, _ = time.Parse(time.RFC3339, j.Modified)
	for _, o := range j.Owners {
		if o.Me {
			f.Mine = true
		} else if f.Owner == "" {
			f.Owner = o.Email
		}
	}
	return f
}

// driveQuoted is s as a string in a Drive search.
func driveQuoted(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// Find lists the spreadsheets whose names hold name, most recently changed first; an empty name
// lists the latest.
func (s *Sheets) Find(ctx context.Context, email, name string, limit int) ([]SpreadsheetFile, error) {
	q := "mimeType = '" + SpreadsheetMIME + "' and trashed = false"
	if name = strings.TrimSpace(name); name != "" {
		q += " and name contains " + driveQuoted(name)
	}
	var out struct {
		Files []spreadsheetFileJSON `json:"files"`
	}
	err := s.api().call(ctx, email, http.MethodGet, s.drive(), url.Values{
		"q": {q}, "orderBy": {"modifiedTime desc"}, "pageSize": {strconv.Itoa(limit)}, "spaces": {"drive"},
		"fields": {"files(id,name,modifiedTime,owners(emailAddress,me))"}, "supportsAllDrives": {"true"}, "includeItemsFromAllDrives": {"true"},
	}, nil, &out)
	if err != nil {
		return nil, err
	}
	files := make([]SpreadsheetFile, 0, len(out.Files))
	for _, f := range out.Files {
		if ValidSpreadsheetID(f.ID) {
			files = append(files, f.file())
		}
	}
	return files, nil
}

// Tab is one sheet of a spreadsheet.
type Tab struct {
	ID     int64
	Title  string
	Index  int
	Hidden bool
	Rows   int
	Cols   int
	Frozen int
	// Charts are the titles of the charts on it.
	Charts []string
	Banded bool
	Filter bool
}

// Book is a spreadsheet and its tabs.
type Book struct {
	ID       string
	Title    string
	Locale   string
	TimeZone string
	Tabs     []Tab
}

// Book reads a spreadsheet's name and tabs.
func (s *Sheets) Book(ctx context.Context, email, id string) (Book, error) {
	if !ValidSpreadsheetID(id) {
		return Book{}, &Error{Status: http.StatusNotFound, Code: "notFound"}
	}
	var j struct {
		ID         string `json:"spreadsheetId"`
		Properties struct {
			Title    string `json:"title"`
			Locale   string `json:"locale"`
			TimeZone string `json:"timeZone"`
		} `json:"properties"`
		Sheets []struct {
			Properties struct {
				ID     int64  `json:"sheetId"`
				Title  string `json:"title"`
				Index  int    `json:"index"`
				Hidden bool   `json:"hidden"`
				Grid   struct {
					Rows   int `json:"rowCount"`
					Cols   int `json:"columnCount"`
					Frozen int `json:"frozenRowCount"`
				} `json:"gridProperties"`
			} `json:"properties"`
			Charts []struct {
				Spec struct {
					Title string `json:"title"`
				} `json:"spec"`
			} `json:"charts"`
			Banded []json.RawMessage `json:"bandedRanges"`
			Filter json.RawMessage   `json:"basicFilter"`
		} `json:"sheets"`
	}
	err := s.api().call(ctx, email, http.MethodGet, s.sheets()+"/"+id, url.Values{
		"fields": {"spreadsheetId,properties(title,locale,timeZone),sheets(properties(sheetId,title,index,hidden,gridProperties(rowCount,columnCount,frozenRowCount)),charts(spec(title)),bandedRanges(bandedRangeId),basicFilter(range))"},
	}, nil, &j)
	if err != nil {
		return Book{}, err
	}
	b := Book{ID: j.ID, Title: j.Properties.Title, Locale: j.Properties.Locale, TimeZone: j.Properties.TimeZone}
	for _, sh := range j.Sheets {
		t := Tab{
			ID: sh.Properties.ID, Title: sh.Properties.Title, Index: sh.Properties.Index, Hidden: sh.Properties.Hidden,
			Rows: sh.Properties.Grid.Rows, Cols: sh.Properties.Grid.Cols, Frozen: sh.Properties.Grid.Frozen,
			Banded: len(sh.Banded) > 0, Filter: len(sh.Filter) > 0 && string(sh.Filter) != "null",
		}
		for _, c := range sh.Charts {
			t.Charts = append(t.Charts, c.Spec.Title)
		}
		b.Tabs = append(b.Tabs, t)
	}
	return b, nil
}

// Cell is one cell as the sheet holds it.
type Cell struct {
	// Shown is what the sheet shows; Formula is set for a cell that is a formula.
	Shown   string
	Formula string
	// Number, Bool and Text are its value by type; Error marks a formula that failed.
	Number *float64
	Bool   *bool
	Text   *string
	Error  bool
	// Format is its number format's type (DATE, NUMBER, CURRENCY, PERCENT, TIME, DATE_TIME, TEXT,
	// SCIENTIFIC) and Pattern its pattern.
	Format  string
	Pattern string
	// Options are the choices of a dropdown on it; Checkbox marks a checkbox. Ranged marks a
	// dropdown whose choices come from cells elsewhere, and Custom a checkbox with its own ticked
	// and unticked values: neither is written by Kaya.
	Options  []string
	Checkbox bool
	Ranged   bool
	Custom   bool
	// Entered is true when someone typed the cell's value (not a formula); Computed when it shows
	// a value no one typed there, such as one spilled from an ARRAYFORMULA above it.
	Entered  bool
	Computed bool
}

// Empty says the cell holds nothing.
func (c Cell) Empty() bool {
	return c.Formula == "" && c.Number == nil && c.Bool == nil && (c.Text == nil || *c.Text == "") && !c.Error
}

// Typed says someone typed a value into the cell that counts as an entry: not a formula, not
// empty text, and not an unticked checkbox, which every row of a tracker can have.
func (c Cell) Typed() bool {
	switch {
	case !c.Entered || c.Formula != "":
		return false
	case c.Bool != nil:
		return *c.Bool
	case c.Text != nil:
		return *c.Text != ""
	}
	return c.Number != nil
}

type cellJSON struct {
	Shown   string `json:"formattedValue"`
	Entered *struct {
		Formula *string  `json:"formulaValue"`
		Number  *float64 `json:"numberValue"`
		Bool    *bool    `json:"boolValue"`
		Text    *string  `json:"stringValue"`
	} `json:"userEnteredValue"`
	Value struct {
		Number *float64        `json:"numberValue"`
		Bool   *bool           `json:"boolValue"`
		Text   *string         `json:"stringValue"`
		Error  json.RawMessage `json:"errorValue"`
	} `json:"effectiveValue"`
	Validation *struct {
		Condition struct {
			Type   string `json:"type"`
			Values []struct {
				Entered string `json:"userEnteredValue"`
			} `json:"values"`
		} `json:"condition"`
	} `json:"dataValidation"`
	Format struct {
		Number struct {
			Type    string `json:"type"`
			Pattern string `json:"pattern"`
		} `json:"numberFormat"`
	} `json:"effectiveFormat"`
}

// ColumnName is a column's letters, from 0: A, B, ..., Z, AA.
func ColumnName(col int) string {
	name := ""
	for col++; col > 0; col = (col - 1) / 26 {
		name = string(rune('A'+(col-1)%26)) + name
	}
	return name
}

// TabRange is a range on a tab in A1 notation, the tab's name quoted.
func TabRange(tab string, rows, cols int) string {
	return "'" + strings.ReplaceAll(tab, "'", "''") + "'!A1:" + ColumnName(cols-1) + strconv.Itoa(rows)
}

// Cells reads the top left rows by cols cells of a tab, each with its value, formula, format and
// dropdown.
func (s *Sheets) Cells(ctx context.Context, email, id, tab string, rows, cols int) ([][]Cell, error) {
	if !ValidSpreadsheetID(id) {
		return nil, &Error{Status: http.StatusNotFound, Code: "notFound"}
	}
	var j struct {
		Sheets []struct {
			Data []struct {
				Start int `json:"startRow"`
				Rows  []struct {
					Values []cellJSON `json:"values"`
				} `json:"rowData"`
			} `json:"data"`
		} `json:"sheets"`
	}
	err := s.api().call(ctx, email, http.MethodGet, s.sheets()+"/"+id, url.Values{
		"ranges": {TabRange(tab, rows, cols)}, "includeGridData": {"true"},
		"fields": {"sheets(data(startRow,rowData(values(formattedValue,userEnteredValue,effectiveValue,dataValidation(condition(type,values(userEnteredValue))),effectiveFormat(numberFormat)))))"},
	}, nil, &j)
	if err != nil {
		return nil, err
	}
	var grid [][]Cell
	if len(j.Sheets) == 0 || len(j.Sheets[0].Data) == 0 {
		return grid, nil
	}
	for _, r := range j.Sheets[0].Data[0].Rows {
		row := make([]Cell, 0, len(r.Values))
		for _, v := range r.Values {
			c := Cell{
				Shown: v.Shown, Number: v.Value.Number, Bool: v.Value.Bool, Text: v.Value.Text,
				Error: len(v.Value.Error) > 0, Format: v.Format.Number.Type, Pattern: v.Format.Number.Pattern,
			}
			switch {
			case v.Entered == nil:
				c.Computed = !c.Empty()
			case v.Entered.Formula != nil:
				c.Formula = *v.Entered.Formula
			default:
				c.Entered = v.Entered.Number != nil || v.Entered.Bool != nil || v.Entered.Text != nil
			}
			if v.Validation != nil {
				switch v.Validation.Condition.Type {
				case "ONE_OF_LIST":
					for _, o := range v.Validation.Condition.Values {
						c.Options = append(c.Options, o.Entered)
					}
				case "ONE_OF_RANGE":
					c.Ranged = true
				case "BOOLEAN":
					c.Checkbox = true
					c.Custom = len(v.Validation.Condition.Values) > 0
				}
			}
			row = append(row, c)
		}
		grid = append(grid, row)
	}
	return grid, nil
}

// Value is what is written to a cell, by type: a string is always a string, never a formula, so
// text that came from someone else can never run as one.
type Value struct {
	// Kind is "string", "number", "bool", "formula" or "" to clear the cell.
	Kind    string
	Text    string
	Number  float64
	Bool    bool
	Formula string
}

// String is text, written as text even when it begins with =.
func String(s string) Value { return Value{Kind: "string", Text: s} }

// Number is a number, or a date or time as the number a sheet keeps it as.
func Number(n float64) Value { return Value{Kind: "number", Number: n} }

// Bool ticks or unticks a checkbox.
func Bool(b bool) Value { return Value{Kind: "bool", Bool: b} }

// Formula is a formula Kaya built itself; never one made of anyone's text.
func Formula(f string) Value { return Value{Kind: "formula", Formula: f} }

func (v Value) entered() map[string]any {
	switch v.Kind {
	case "string":
		return map[string]any{"stringValue": v.Text}
	case "number":
		return map[string]any{"numberValue": v.Number}
	case "bool":
		return map[string]any{"boolValue": v.Bool}
	case "formula":
		return map[string]any{"formulaValue": v.Formula}
	}
	return nil
}

// CellWrite is one cell to set: its tab, and its row and column from 0. Format, when set, is a
// number format (type and pattern) to give the cell with its value, such as a date's.
type CellWrite struct {
	Tab           int64
	Row, Col      int
	Value         Value
	FormatType    string
	FormatPattern string
}

// UpdateRequest is the batchUpdate request that sets w.
func UpdateRequest(w CellWrite) map[string]any {
	cell := map[string]any{}
	fields := "userEnteredValue"
	if e := w.Value.entered(); e != nil {
		cell["userEnteredValue"] = e
	}
	if w.FormatType != "" {
		cell["userEnteredFormat"] = map[string]any{"numberFormat": map[string]any{"type": w.FormatType, "pattern": w.FormatPattern}}
		fields += ",userEnteredFormat.numberFormat"
	}
	return map[string]any{"updateCells": map[string]any{
		"range": map[string]any{"sheetId": w.Tab, "startRowIndex": w.Row, "endRowIndex": w.Row + 1, "startColumnIndex": w.Col, "endColumnIndex": w.Col + 1},
		"rows":  []any{map[string]any{"values": []any{cell}}}, "fields": fields,
	}}
}

// Batch sends requests to the spreadsheet in one batchUpdate, which Google applies all or none,
// and returns its replies in order.
func (s *Sheets) Batch(ctx context.Context, email, id string, requests []any) ([]json.RawMessage, error) {
	if !ValidSpreadsheetID(id) {
		return nil, &Error{Status: http.StatusNotFound, Code: "notFound"}
	}
	if len(requests) == 0 {
		return nil, nil
	}
	var out struct {
		Replies []json.RawMessage `json:"replies"`
	}
	err := s.api().call(ctx, email, http.MethodPost, s.sheets()+"/"+id+":batchUpdate", nil, map[string]any{"requests": requests}, &out)
	return out.Replies, err
}

// Update sets cells, all or none.
func (s *Sheets) Update(ctx context.Context, email, id string, writes []CellWrite) error {
	requests := make([]any, len(writes))
	for i, w := range writes {
		requests[i] = UpdateRequest(w)
	}
	_, err := s.Batch(ctx, email, id, requests)
	return err
}

// Create makes a spreadsheet named name in the account's Drive. With a key, a second call with
// the same key makes nothing and returns the first, so a yes run twice makes one sheet.
func (s *Sheets) Create(ctx context.Context, email, key, name string) (SpreadsheetFile, error) {
	fields := "id,name,modifiedTime,owners(emailAddress,me)"
	if key != "" {
		var found struct {
			Files []spreadsheetFileJSON `json:"files"`
		}
		q := "appProperties has { key='kaya_key' and value=" + driveQuoted(key) + " } and trashed = false"
		if err := s.api().call(ctx, email, http.MethodGet, s.drive(), url.Values{
			"q": {q}, "pageSize": {"1"}, "spaces": {"drive"}, "fields": {"files(" + fields + ")"},
		}, nil, &found); err != nil {
			return SpreadsheetFile{}, err
		}
		if len(found.Files) > 0 && ValidSpreadsheetID(found.Files[0].ID) {
			return found.Files[0].file(), nil
		}
	}
	body := map[string]any{"name": name, "mimeType": SpreadsheetMIME}
	if key != "" {
		body["appProperties"] = map[string]string{"kaya_key": key}
	}
	var made spreadsheetFileJSON
	if err := s.api().call(ctx, email, http.MethodPost, s.drive(), url.Values{"fields": {fields}}, body, &made); err != nil {
		return SpreadsheetFile{}, err
	}
	if !ValidSpreadsheetID(made.ID) {
		return SpreadsheetFile{}, fmt.Errorf("drive answered a spreadsheet id that is not one")
	}
	return made.file(), nil
}
