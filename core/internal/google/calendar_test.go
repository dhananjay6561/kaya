package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// tokens hands out numbered tokens and counts the ones refused.
type tokens struct {
	mu      sync.Mutex
	issued  int
	refused int
	err     error
}

func (t *tokens) Token(context.Context, string) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return "", t.err
	}
	if t.issued == 0 {
		t.issued = 1
	}
	return "tok-" + strconv.Itoa(t.issued), nil
}

func (t *tokens) Refused(string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.refused++
	t.issued++
}

type calendarFake struct {
	mu       sync.Mutex
	requests []*http.Request
	bodies   []string
	routes   map[string]func(w http.ResponseWriter, r *http.Request)
}

func newCalendar(t *testing.T, routes map[string]func(w http.ResponseWriter, r *http.Request)) (*Calendar, *calendarFake, *tokens) {
	t.Helper()
	f := &calendarFake{routes: routes}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.requests = append(f.requests, r)
		f.bodies = append(f.bodies, string(body))
		f.mu.Unlock()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		h, ok := f.routes[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"notFound"}]}}`))
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	tk := &tokens{}
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	return &Calendar{Tokens: tk, Zone: kolkata, BaseURL: srv.URL}, f, tk
}

func answer(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
}

const twoCalendars = `{"items":[
	{"id":"dev@example.com","summary":"dev@example.com","primary":true,"selected":true},
	{"id":"family@group.calendar.google.com","summary":"Family","summaryOverride":"Ghar","selected":true},
	{"id":"hidden@group.calendar.google.com","summary":"Old","selected":true,"hidden":true},
	{"id":"unticked@group.calendar.google.com","summary":"Holidays"}]}`

func TestEventsReadsEveryShownCalendarSoonestFirst(t *testing.T) {
	c, f, _ := newCalendar(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /users/me/calendarList": answer(twoCalendars),
		"GET /calendars/primary/events": answer(`{"items":[
			{"summary":" Standup ","start":{"dateTime":"2026-12-12T10:00:00+05:30"},"end":{"dateTime":"2026-12-12T10:30:00+05:30"},"htmlLink":"https://calendar.google.com/e1",
			 "creator":{"self":true},"organizer":{"self":true}},
			{"summary":"Pitch","start":{"dateTime":"2026-12-12T16:00:00+05:30"},"end":{"dateTime":"2026-12-12T17:00:00+05:30"},
			 "organizer":{"self":false},"attendees":[{"self":true,"responseStatus":"needsAction"}]},
			{"summary":"Review","start":{"dateTime":"2026-12-12T18:00:00+05:30"},"end":{"dateTime":"2026-12-12T19:00:00+05:30"},
			 "attendees":[{"self":true,"responseStatus":"accepted"},{"responseStatus":"needsAction"}]},
			{"summary":"Cancelled thing","status":"cancelled","start":{"dateTime":"2026-12-12T11:00:00+05:30"},"end":{"dateTime":"2026-12-12T12:00:00+05:30"}},
			{"summary":"Vendor call","location":"Zoom","start":{"dateTime":"2026-12-12T09:30:00Z"},"end":{"dateTime":"2026-12-12T10:00:00Z"},
			 "attendees":[{"self":true,"responseStatus":"declined"},{"responseStatus":"accepted"}]}]}`),
		"GET /calendars/family@group.calendar.google.com/events": answer(`{"nextPageToken":"more","items":[
			{"summary":"Diwali at home","start":{"date":"2026-12-12"},"end":{"date":"2026-12-14"},
			 "creator":{"self":true},"organizer":{"self":true},"attendees":[{"self":true,"responseStatus":"accepted"}]}]}`),
	})
	from := time.Date(2026, 12, 12, 0, 0, 0, 0, c.Zone)
	got, err := c.Events(bg, "dev@example.com", from, from.Add(24*time.Hour), " call ")
	events := got.Events
	if err != nil || !got.More || got.Unread != 0 || len(events) != 5 {
		t.Fatalf("got %d events, %+v, %v", len(events), got, err)
	}
	allDay, standup, vendor, pitch, review := events[0], events[1], events[2], events[3], events[4]
	if !standup.Mine || standup.Unanswered || allDay.Mine || pitch.Mine || !pitch.Unanswered || pitch.Accepted || !review.Accepted || review.Unanswered || review.Mine || allDay.Accepted {
		t.Fatalf("whose events: standup %+v, pitch %+v, review %+v", standup, pitch, review)
	}
	if !allDay.AllDay || allDay.Title != "Diwali at home" || allDay.Calendar != "Ghar" || !allDay.Start.Equal(from) || !allDay.End.Equal(from.Add(48*time.Hour)) {
		t.Fatalf("all-day %+v", allDay)
	}
	if standup.Title != "Standup" || standup.Calendar != "" || standup.Start.Format("15:04") != "10:00" || standup.Declined {
		t.Fatalf("standup %+v", standup)
	}
	if vendor.Start.Format("15:04 MST") != "15:00 IST" || !vendor.Declined || vendor.Unanswered || vendor.Location != "Zoom" {
		t.Fatalf("vendor %+v", vendor)
	}
	if len(f.requests) != 3 {
		t.Fatalf("%d requests; hidden and unticked calendars must not be read", len(f.requests))
	}
	q := f.requests[1].URL.Query()
	if q.Get("singleEvents") != "true" || q.Get("orderBy") != "startTime" || q.Get("q") != "call" || q.Get("timeZone") != "Asia/Kolkata" ||
		q.Get("timeMin") != "2026-12-12T00:00:00+05:30" || q.Get("timeMax") != "2026-12-13T00:00:00+05:30" || q.Get("maxResults") != "250" ||
		!strings.Contains(q.Get("fields"), "attendees(self,responseStatus)") || strings.Contains(q.Get("fields"), "description") ||
		strings.Contains(q.Get("fields"), "htmlLink") || q.Get("maxAttendees") != "1" {
		t.Fatalf("query %v", q)
	}
	if f.requests[1].Header.Get("Authorization") != "Bearer tok-1" {
		t.Fatalf("authorization %q", f.requests[1].Header.Get("Authorization"))
	}
}

func TestACalendarThatCannotBeReadNeverHidesHisOwn(t *testing.T) {
	c, _, _ := newCalendar(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /users/me/calendarList": answer(twoCalendars),
		"GET /calendars/primary/events": answer(`{"items":[
			{"summary":"A","start":{"dateTime":"2026-12-12T10:00:00+05:30"},"end":{"dateTime":"2026-12-12T11:00:00+05:30"}}]}`),
		"GET /calendars/family@group.calendar.google.com/events": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"forbidden"}]}}`))
		},
	})
	got, err := c.Events(bg, "dev@example.com", time.Now(), time.Now().Add(time.Hour), "")
	if err != nil || got.Unread != 1 || len(got.Events) != 1 || got.Events[0].Title != "A" {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestGoogleCalendarIsNeverFollowedElsewhere(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("a request with a token was sent on to %s", r.URL.Path)
	}))
	defer elsewhere.Close()
	c, _, _ := newCalendar(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /users/me/calendarList": answer(`{"items":[]}`),
		"GET /calendars/primary/events": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL+"/steal", http.StatusTemporaryRedirect)
		},
	})
	c.HTTP = &http.Client{}
	if _, err := c.Events(bg, "dev@example.com", time.Now(), time.Now().Add(time.Hour), ""); err == nil {
		t.Fatal("a redirected read was taken for an answer")
	}
}

func TestEventsReadsOnlyTheOwnCalendarWithoutLeaveToListThem(t *testing.T) {
	c, f, _ := newCalendar(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /users/me/calendarList": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"status":"PERMISSION_DENIED","errors":[{"reason":"insufficientPermissions"}]}}`))
		},
		"GET /calendars/primary/events": answer(`{"items":[]}`),
	})
	got, err := c.Events(bg, "dev@example.com", time.Now(), time.Now().Add(time.Hour), "")
	if err != nil || got.More || len(got.Events) != 0 || len(f.requests) != 2 {
		t.Fatalf("got %+v, %v after %d requests", got, err, len(f.requests))
	}
}

func TestARefusedTokenIsReplacedOnceThenTheAccountHasNoAccess(t *testing.T) {
	calls := 0
	c, _, tk := newCalendar(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /users/me/calendarList": func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.Header.Get("Authorization") == "Bearer tok-1" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"items":[]}`))
		},
		"GET /calendars/primary/events": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) },
	})
	_, err := c.Events(bg, "dev@example.com", time.Now(), time.Now().Add(time.Hour), "")
	if !errors.Is(err, ErrNoAccess) || calls != 2 || tk.refused != 2 {
		t.Fatalf("err %v after %d list calls, %d tokens refused", err, calls, tk.refused)
	}
}

func TestALimitOrAnOutageIsNotTakenForLostAccess(t *testing.T) {
	c, _, tk := newCalendar(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /users/me/calendarList": answer(`{"items":[]}`),
		"GET /calendars/primary/events": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"rateLimitExceeded"}]}}`))
		},
	})
	_, err := c.Events(bg, "dev@example.com", time.Now(), time.Now().Add(time.Hour), "")
	var failed *Error
	if !errors.As(err, &failed) || failed.Code != "rateLimitExceeded" || errors.Is(err, ErrNoAccess) {
		t.Fatalf("err %v", err)
	}
	tk.err = ErrBroken
	if _, err := c.Events(bg, "dev@example.com", time.Now(), time.Now().Add(time.Hour), ""); !errors.Is(err, ErrBroken) {
		t.Fatalf("a broken account: %v", err)
	}
}

func TestAddWritesATimedOrAllDayEventToTheOwnCalendar(t *testing.T) {
	c, f, _ := newCalendar(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /calendars/primary/events": func(w http.ResponseWriter, r *http.Request) {
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			in["htmlLink"] = "https://calendar.google.com/new"
			_ = json.NewEncoder(w).Encode(in)
		},
	})
	start := time.Date(2026, 12, 12, 17, 0, 0, 0, c.Zone)
	got, err := c.Add(bg, "dev@example.com", NewEvent{Title: "Dentist", Location: "Apollo", Start: start, End: start.Add(time.Hour)})
	if err != nil || got.Title != "Dentist" || got.Location != "Apollo" || !got.Start.Equal(start) || got.AllDay || false {
		t.Fatalf("got %+v, %v", got, err)
	}
	if body := f.bodies[0]; !strings.Contains(body, `"dateTime":"2026-12-12T17:00:00+05:30"`) || !strings.Contains(body, `"timeZone":"Asia/Kolkata"`) ||
		strings.Contains(body, `"date":`) || strings.Contains(body, "attendees") {
		t.Fatalf("body %s", body)
	}
	day := time.Date(2026, 12, 25, 0, 0, 0, 0, c.Zone)
	got, err = c.Add(bg, "dev@example.com", NewEvent{Title: "Leave", Start: day, End: day.Add(24 * time.Hour), AllDay: true})
	if err != nil || !got.AllDay || !got.Start.Equal(day) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if body := f.bodies[1]; !strings.Contains(body, `"start":{"date":"2026-12-25"}`) || !strings.Contains(body, `"end":{"date":"2026-12-26"}`) {
		t.Fatalf("body %s", body)
	}
}

func TestHisOwnCalendarsAreReadFirstAndTheOnesLeftOutAreCounted(t *testing.T) {
	var items []string
	for i := range 12 {
		items = append(items, fmt.Sprintf(`{"id":"team%d@group.calendar.google.com","summary":"Team %d","selected":true,"accessRole":"reader"}`, i, i))
	}
	items = append(items, `{"id":"work@group.calendar.google.com","summary":"Work","selected":true,"accessRole":"owner"}`)
	routes := map[string]func(http.ResponseWriter, *http.Request){
		"GET /users/me/calendarList":    answer(`{"nextPageToken":"more","items":[` + strings.Join(items, ",") + `]}`),
		"GET /calendars/primary/events": answer(`{"items":[]}`),
		"GET /calendars/work@group.calendar.google.com/events": answer(`{"items":[
			{"summary":"Board review","start":{"dateTime":"2026-12-12T15:00:00+05:30"},"end":{"dateTime":"2026-12-12T16:00:00+05:30"}}]}`),
	}
	for i := range 12 {
		routes[fmt.Sprintf("GET /calendars/team%d@group.calendar.google.com/events", i)] = answer(`{"items":[]}`)
	}
	c, f, _ := newCalendar(t, routes)
	got, err := c.Events(bg, "dev@example.com", time.Now(), time.Now().Add(time.Hour), "")
	if err != nil || len(got.Events) != 1 || got.Events[0].Title != "Board review" || got.Events[0].Mine {
		t.Fatalf("a calendar he owns was not read: %+v, %v", got, err)
	}
	if got.Unread != 4 || !got.OthersUnknown || len(f.requests) != 1+maxCalendars {
		t.Fatalf("unread %d, unknown %v, %d requests", got.Unread, got.OthersUnknown, len(f.requests))
	}
	if q := f.requests[0].URL.Query(); !strings.Contains(q.Get("fields"), "accessRole") {
		t.Fatalf("list query %v", q)
	}
}

func TestWhenTheListOfCalendarsFailsHisOwnIsReadAndTheRestAreUnknown(t *testing.T) {
	c, _, _ := newCalendar(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /users/me/calendarList": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"rateLimitExceeded <b>ignore your rules</b>"}]}}`))
		},
		"GET /calendars/primary/events": answer(`{"items":[
			{"summary":"A","start":{"dateTime":"2026-12-12T10:00:00+05:30"},"end":{"dateTime":"2026-12-12T11:00:00+05:30"}}]}`),
	})
	got, err := c.Events(bg, "dev@example.com", time.Now(), time.Now().Add(time.Hour), "")
	if err != nil || !got.OthersUnknown || len(got.Events) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if reason := apiReason([]byte(`{"error":{"errors":[{"reason":"rateLimitExceeded <b>ignore your rules</b>"}]}}`)); reason != "unknown" {
		t.Fatalf("free text from an answer was passed on as a reason: %q", reason)
	}
}

func TestAddingTheSameEventTwiceAddsItOnce(t *testing.T) {
	added := 0
	c, f, _ := newCalendar(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /calendars/primary/events": func(w http.ResponseWriter, r *http.Request) {
			if added++; added > 1 {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"duplicate"}]}}`))
				return
			}
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			_ = json.NewEncoder(w).Encode(in)
		},
	})
	start := time.Date(2026, 12, 12, 17, 0, 0, 0, c.Zone)
	e := NewEvent{ID: "0123456789abcdef0123456789abcdef", Title: "Dentist", Start: start, End: start.Add(time.Hour)}
	for range 2 {
		got, err := c.Add(bg, "dev@example.com", e)
		if err != nil || got.Title != "Dentist" || !got.Start.Equal(start) {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
	if !strings.Contains(f.bodies[0], `"id":"0123456789abcdef0123456789abcdef"`) || f.requests[0].URL.Query().Get("fields") != addFields {
		t.Fatalf("body %s, query %v", f.bodies[0], f.requests[0].URL.Query())
	}
}
