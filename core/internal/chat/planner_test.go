package chat

import (
	"strings"
	"testing"
	"time"
)

func TestCalendarWorksOutTheDaysThatWordsForTimeStandFor(t *testing.T) {
	ist := zone(t, "Asia/Kolkata")
	for _, c := range []struct {
		today time.Time
		want  []string
	}{
		{time.Date(2026, 11, 29, 18, 0, 0, 0, ist), []string{
			"today is Sunday 29 November 2026 (Asia/Kolkata), 2026-11-29",
			"Yesterday 2026-11-28, the day before 2026-11-27",
			"This week 2026-11-23 to 2026-11-29; last week 2026-11-16 to 2026-11-22",
			"This month 2026-11-01 to 2026-11-29; last month 2026-10-01 to 2026-10-31",
			"January to November are in 2026, December is in 2025.",
		}},
		{time.Date(2027, 1, 1, 9, 0, 0, 0, ist), []string{
			"Yesterday 2026-12-31",
			"This week 2026-12-28 to 2027-01-01; last week 2026-12-21 to 2026-12-27",
			"last month 2026-12-01 to 2026-12-31",
			"January is in 2027, February to December are in 2026.",
		}},
		{time.Date(2026, 12, 7, 9, 0, 0, 0, ist), []string{
			"This week 2026-12-07 to 2026-12-07; last week 2026-11-30 to 2026-12-06",
			"January to December are in 2026.",
		}},
	} {
		got := calendar(c.today)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("calendar for %s lacks %q:\n%s", c.today.Format(time.DateOnly), w, got)
			}
		}
	}
}

func TestPlannerExamplesCarryTodaysDates(t *testing.T) {
	ist := zone(t, "Asia/Kolkata")
	got := examples(time.Date(2026, 11, 29, 18, 0, 0, 0, ist))
	for _, w := range []string{
		`"Rahul kya bola", people ["Rahul"], newest false, from and to "2026-11-28"`,
		`from and to "2026-11-25"`, `from "2026-11-16", to "2026-11-22"`,
		`from "2026-04-01", to "2026-04-30"`, `from "2025-12-01", to "2025-12-31"`,
	} {
		if !strings.Contains(got, w) {
			t.Errorf("the examples lack %s", w)
		}
	}
	if strings.Contains(got, "{") {
		t.Error("a date in the examples was left unfilled")
	}
	if got := examples(time.Date(2026, 12, 3, 9, 0, 0, 0, ist)); !strings.Contains(got, `from "2026-12-01", to "2026-12-31"`) {
		t.Error("in December, December is this year's")
	}
}
