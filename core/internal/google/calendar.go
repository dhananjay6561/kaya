package google

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Scopes the calendar tools ask for, the narrowest that do the job: reading events on every
// calendar, writing them only on calendars DJ owns, and knowing which calendars he has.
// ScopeCalendarEvents is the wider scope that covers both the first two; it is never asked for,
// but an account that has it may use the tools.
const (
	ScopeCalendarRead   = "https://www.googleapis.com/auth/calendar.events.readonly"
	ScopeCalendarWrite  = "https://www.googleapis.com/auth/calendar.events.owned"
	ScopeCalendarList   = "https://www.googleapis.com/auth/calendar.calendarlist.readonly"
	ScopeCalendarEvents = "https://www.googleapis.com/auth/calendar.events"
)

// CalendarURL is Google Calendar's API.
const CalendarURL = "https://www.googleapis.com/calendar/v3"

// ErrNoAccess is Google refusing a call for want of permission: the account never allowed it, or
// took it away. The account must be connected again.
var ErrNoAccess = errors.New("google did not allow this for the account")

// TokenSource hands out access tokens for connected accounts.
type TokenSource interface {
	Token(ctx context.Context, email string) (string, error)
	// Refused drops the access token kept for an account after Google refused it, so the next one
	// is fresh.
	Refused(email string)
}

// Calendar reads and writes events in DJ's Google calendars.
type Calendar struct {
	Tokens TokenSource
	// Zone is DJ's time zone, which all-day events are read in.
	Zone *time.Location
	// BaseURL is the API's address; empty means CalendarURL.
	BaseURL string
	// HTTP is the client used; nil means one with a 15 second timeout.
	HTTP *http.Client
}

// Event is an event in a calendar.
type Event struct {
	Title    string
	Location string
	// Calendar is the name of the calendar it is in; empty for the account's own.
	Calendar string
	Start    time.Time
	// End is when it ends; for an all-day event, the start of the day after its last.
	End    time.Time
	AllDay bool
	// Declined says DJ answered no to it, and Unanswered that it is an invitation he has not
	// answered: anyone can send one, so it is no commitment of his.
	Declined   bool
	Unanswered bool
	Link       string
}

// NewEvent is an event to add to the account's own calendar.
type NewEvent struct {
	Title    string
	Location string
	Start    time.Time
	End      time.Time
	AllDay   bool
}

// maxCalendars is the most calendars read for one question.
const maxCalendars = 10

type eventTime struct {
	DateTime string `json:"dateTime,omitempty"`
	Date     string `json:"date,omitempty"`
	TimeZone string `json:"timeZone,omitempty"`
}

type eventJSON struct {
	Summary   string    `json:"summary"`
	Location  string    `json:"location,omitempty"`
	Status    string    `json:"status,omitempty"`
	HTMLLink  string    `json:"htmlLink,omitempty"`
	Start     eventTime `json:"start"`
	End       eventTime `json:"end"`
	Attendees []struct {
		Self     bool   `json:"self"`
		Response string `json:"responseStatus"`
	} `json:"attendees,omitempty"`
}

func (c *Calendar) base() string { return cmp.Or(strings.TrimRight(c.BaseURL, "/"), CalendarURL) }

func (c *Calendar) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// call sends one request as the account and reads a JSON answer into out. A token Google refuses
// is replaced once; a refusal for want of permission is ErrNoAccess.
func (c *Calendar) call(ctx context.Context, email, method, path string, query url.Values, body, out any) error {
	var sent []byte
	if body != nil {
		var err error
		if sent, err = json.Marshal(body); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		token, err := c.Tokens.Token(ctx, email)
		if err != nil {
			return err
		}
		target := c.base() + path
		if len(query) > 0 {
			target += "?" + query.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(sent))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.client().Do(req)
		if err != nil {
			var urlErr *url.Error
			if errors.As(err, &urlErr) {
				err = urlErr.Err
			}
			return fmt.Errorf("could not reach google calendar: %w", err)
		}
		answer, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
		_ = res.Body.Close()
		if err != nil {
			return fmt.Errorf("could not read google calendar's answer: %w", err)
		}
		switch {
		case res.StatusCode == http.StatusUnauthorized && attempt == 0:
			c.Tokens.Refused(email)
			continue
		case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden && scopeRefused(answer):
			return ErrNoAccess
		case res.StatusCode/100 != 2:
			return &Error{Status: res.StatusCode, Code: apiReason(answer)}
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(answer, out); err != nil {
			return errors.New("google calendar's answer was not valid JSON")
		}
		return nil
	}
}

type apiFailure struct {
	Error struct {
		Status string `json:"status"`
		Errors []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	} `json:"error"`
}

func apiReason(body []byte) string {
	var f apiFailure
	if json.Unmarshal(body, &f) != nil {
		return "unknown"
	}
	if len(f.Error.Errors) > 0 && f.Error.Errors[0].Reason != "" {
		return f.Error.Errors[0].Reason
	}
	return cmp.Or(f.Error.Status, "unknown")
}

// scopeRefused says whether a 403 is about permission the token lacks, as against a limit.
func scopeRefused(body []byte) bool {
	reason := apiReason(body)
	return reason == "insufficientPermissions" || reason == "PERMISSION_DENIED" || reason == "forbidden" ||
		bytes.Contains(body, []byte("ACCESS_TOKEN_SCOPE_INSUFFICIENT"))
}

type calendarRef struct{ id, name string }

// calendars are the calendars DJ keeps shown in Google Calendar, his own first. Without leave to
// list them, only his own is read.
func (c *Calendar) calendars(ctx context.Context, email string) ([]calendarRef, error) {
	var list struct {
		Items []struct {
			ID       string `json:"id"`
			Summary  string `json:"summary"`
			Override string `json:"summaryOverride"`
			Primary  bool   `json:"primary"`
			Selected bool   `json:"selected"`
			Hidden   bool   `json:"hidden"`
		} `json:"items"`
	}
	err := c.call(ctx, email, http.MethodGet, "/users/me/calendarList", url.Values{"minAccessRole": {"reader"}, "maxResults": {"250"}}, nil, &list)
	if errors.Is(err, ErrNoAccess) {
		return []calendarRef{{id: "primary"}}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []calendarRef{{id: "primary"}}
	for _, it := range list.Items {
		if it.Primary || it.Hidden || !it.Selected || len(out) >= maxCalendars {
			continue
		}
		out = append(out, calendarRef{id: it.ID, name: cmp.Or(it.Override, it.Summary)})
	}
	return out, nil
}

func (c *Calendar) when(t eventTime) (time.Time, bool, error) {
	if t.Date != "" {
		day, err := time.ParseInLocation("2006-01-02", t.Date, c.Zone)
		return day, true, err
	}
	at, err := time.Parse(time.RFC3339, t.DateTime)
	return at.In(c.Zone), false, err
}

// Events returns the account's events that overlap from..to, soonest first, at most limit, and
// whether there were more. query, when given, keeps only events whose text matches it. Cancelled
// events are left out; ones DJ declined are marked.
func (c *Calendar) Events(ctx context.Context, email string, from, to time.Time, query string, limit int) ([]Event, bool, error) {
	calendars, err := c.calendars(ctx, email)
	if err != nil {
		return nil, false, err
	}
	var all []Event
	more := false
	for _, cal := range calendars {
		q := url.Values{
			"timeMin": {from.Format(time.RFC3339)}, "timeMax": {to.Format(time.RFC3339)},
			"singleEvents": {"true"}, "orderBy": {"startTime"}, "maxResults": {strconv.Itoa(limit)},
			"timeZone": {c.Zone.String()},
		}
		if query = strings.TrimSpace(query); query != "" {
			q.Set("q", query)
		}
		var page struct {
			Next  string      `json:"nextPageToken"`
			Items []eventJSON `json:"items"`
		}
		err := c.call(ctx, email, http.MethodGet, "/calendars/"+url.PathEscape(cal.id)+"/events", q, nil, &page)
		var failed *Error
		if errors.As(err, &failed) && failed.Status == http.StatusNotFound && cal.id != "primary" {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		more = more || page.Next != ""
		for _, it := range page.Items {
			if it.Status == "cancelled" {
				continue
			}
			start, allDay, err := c.when(it.Start)
			if err != nil {
				continue
			}
			end, _, err := c.when(it.End)
			if err != nil {
				continue
			}
			e := Event{
				Title: strings.TrimSpace(it.Summary), Location: strings.TrimSpace(it.Location), Calendar: cal.name,
				Start: start, End: end, AllDay: allDay, Link: it.HTMLLink,
			}
			for _, a := range it.Attendees {
				e.Declined = e.Declined || a.Self && a.Response == "declined"
				e.Unanswered = e.Unanswered || a.Self && a.Response == "needsAction"
			}
			all = append(all, e)
		}
	}
	slices.SortStableFunc(all, func(a, b Event) int { return a.Start.Compare(b.Start) })
	if len(all) > limit {
		all, more = all[:limit], true
	}
	return all, more, nil
}

func (c *Calendar) written(t time.Time, allDay bool) eventTime {
	if allDay {
		return eventTime{Date: t.In(c.Zone).Format("2006-01-02")}
	}
	return eventTime{DateTime: t.Format(time.RFC3339), TimeZone: c.Zone.String()}
}

// Add puts an event in the account's own calendar and returns it as Google kept it.
func (c *Calendar) Add(ctx context.Context, email string, e NewEvent) (Event, error) {
	body := eventJSON{Summary: e.Title, Location: e.Location, Start: c.written(e.Start, e.AllDay), End: c.written(e.End, e.AllDay)}
	var kept eventJSON
	if err := c.call(ctx, email, http.MethodPost, "/calendars/primary/events", nil, body, &kept); err != nil {
		return Event{}, err
	}
	start, allDay, err := c.when(kept.Start)
	if err != nil {
		return Event{}, errors.New("google calendar's answer held no start time")
	}
	end, _, err := c.when(kept.End)
	if err != nil {
		return Event{}, errors.New("google calendar's answer held no end time")
	}
	return Event{Title: kept.Summary, Location: kept.Location, Start: start, End: end, AllDay: allDay, Link: kept.HTMLLink}, nil
}
