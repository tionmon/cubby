package fetchurl

import (
	"errors"
	"testing"
	"time"
)

func TestParseCronValidAndNextAfter(t *testing.T) {
	loc := time.Local

	t.Run("every_15_minutes", func(t *testing.T) {
		cs, err := ParseCron("*/15 * * * *")
		if err != nil {
			t.Fatalf("ParseCron failed: %v", err)
		}
		// 2026-06-15 10:00:00 -> 10:15:00
		base := time.Date(2026, 6, 15, 10, 0, 0, 0, loc)
		got := cs.NextAfter(base)
		want := time.Date(2026, 6, 15, 10, 15, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("NextAfter(%v) = %v, want %v", base, got, want)
		}

		// 10:14:59 -> 10:15:00
		base2 := time.Date(2026, 6, 15, 10, 14, 59, 0, loc)
		got2 := cs.NextAfter(base2)
		if !got2.Equal(want) {
			t.Fatalf("NextAfter(%v) = %v, want %v", base2, got2, want)
		}

		// 10:45:00 -> 11:00:00
		base3 := time.Date(2026, 6, 15, 10, 45, 0, 0, loc)
		got3 := cs.NextAfter(base3)
		want3 := time.Date(2026, 6, 15, 11, 0, 0, 0, loc)
		if !got3.Equal(want3) {
			t.Fatalf("NextAfter(%v) = %v, want %v", base3, got3, want3)
		}
	})

	t.Run("weekdays_0330", func(t *testing.T) {
		cs, err := ParseCron("30 3 * * 1-5")
		if err != nil {
			t.Fatalf("ParseCron failed: %v", err)
		}
		// 2026-06-19 is a Friday. At 03:30:00, next should be Monday 2026-06-22 03:30:00.
		fri := time.Date(2026, 6, 19, 3, 30, 0, 0, loc)
		if fri.Weekday() != time.Friday {
			t.Fatalf("expected Friday, got %v", fri.Weekday())
		}
		got := cs.NextAfter(fri)
		want := time.Date(2026, 6, 22, 3, 30, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("NextAfter(%v) = %v, want %v", fri, got, want)
		}

		// Before 03:30 on Friday -> same day 03:30
		friEarly := time.Date(2026, 6, 19, 3, 29, 45, 0, loc)
		got2 := cs.NextAfter(friEarly)
		want2 := time.Date(2026, 6, 19, 3, 30, 0, 0, loc)
		if !got2.Equal(want2) {
			t.Fatalf("NextAfter(%v) = %v, want %v", friEarly, got2, want2)
		}
	})

	t.Run("aliases", func(t *testing.T) {
		base := time.Date(2026, 6, 15, 14, 20, 0, 0, loc) // Monday

		cases := []struct {
			expr string
			want time.Time
		}{
			{"@daily", time.Date(2026, 6, 16, 0, 0, 0, 0, loc)},
			{"@DAILY", time.Date(2026, 6, 16, 0, 0, 0, 0, loc)},
			{"@hourly", time.Date(2026, 6, 15, 15, 0, 0, 0, loc)},
			{"@weekly", time.Date(2026, 6, 21, 0, 0, 0, 0, loc)}, // Sunday
			{"@every_30m", time.Date(2026, 6, 15, 14, 30, 0, 0, loc)},
			{"@monthly", time.Date(2026, 7, 1, 0, 0, 0, 0, loc)},
		}

		for _, tc := range cases {
			cs, err := ParseCron(tc.expr)
			if err != nil {
				t.Fatalf("ParseCron(%q) unexpected error: %v", tc.expr, err)
			}
			got := cs.NextAfter(base)
			if !got.Equal(tc.want) {
				t.Errorf("ParseCron(%q).NextAfter(%v) = %v, want %v", tc.expr, base, got, tc.want)
			}
		}
	})

	t.Run("stepped_range_comma_and_sunday_7", func(t *testing.T) {
		// Minutes 10,13,16,19 and 55 on Sunday (7 mapped to 0)
		cs, err := ParseCron("10-20/3,55 8 * * 7")
		if err != nil {
			t.Fatalf("ParseCron failed: %v", err)
		}
		// 2026-06-21 is Sunday
		sun := time.Date(2026, 6, 21, 8, 10, 0, 0, loc)
		if sun.Weekday() != time.Sunday {
			t.Fatalf("expected Sunday, got %v", sun.Weekday())
		}
		got := cs.NextAfter(sun)
		want := time.Date(2026, 6, 21, 8, 13, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("got %v, want %v", got, want)
		}

		got2 := cs.NextAfter(time.Date(2026, 6, 21, 8, 19, 0, 0, loc))
		want2 := time.Date(2026, 6, 21, 8, 55, 0, 0, loc)
		if !got2.Equal(want2) {
			t.Fatalf("got %v, want %v", got2, want2)
		}

		// Range ending in 7: 5-7 = Fri, Sat, Sun
		cs2, err := ParseCron("0 12 * * 5-7")
		if err != nil {
			t.Fatalf("ParseCron(5-7) failed: %v", err)
		}
		satNoon := time.Date(2026, 6, 20, 12, 0, 0, 0, loc)
		got3 := cs2.NextAfter(satNoon)
		want3 := time.Date(2026, 6, 21, 12, 0, 0, 0, loc)
		if !got3.Equal(want3) {
			t.Fatalf("5-7 NextAfter(%v) = %v, want %v", satNoon, got3, want3)
		}
	})

	t.Run("leap_year_feb_29", func(t *testing.T) {
		cs, err := ParseCron("0 0 29 2 *")
		if err != nil {
			t.Fatalf("ParseCron(Feb 29) failed: %v", err)
		}
		base := time.Date(2026, 3, 1, 0, 0, 0, 0, loc)
		got := cs.NextAfter(base)
		want := time.Date(2028, 2, 29, 0, 0, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("Feb 29 NextAfter(%v) = %v, want %v", base, got, want)
		}
	})

	t.Run("dom_and_dow_or_semantics", func(t *testing.T) {
		// 1st of month OR Monday
		cs, err := ParseCron("0 9 1 * 1")
		if err != nil {
			t.Fatalf("ParseCron failed: %v", err)
		}
		// 2026-06-14 is Sunday -> next day is Monday 2026-06-15 09:00
		sun := time.Date(2026, 6, 14, 10, 0, 0, 0, loc)
		got := cs.NextAfter(sun)
		want := time.Date(2026, 6, 15, 9, 0, 0, 0, loc)
		if !got.Equal(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestParseCronInvalid(t *testing.T) {
	invalid := []string{
		"",
		"   ",
		"* * * *",
		"* * * * * *",
		"60 * * * *",
		"-1 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * 32 * *",
		"* * * 0 *",
		"* * * 13 *",
		"* * * * 8",
		"*/0 * * * *",
		"*/-2 * * * *",
		"1-10/0 * * * *",
		"10-5 * * * *",
		"1,,2 * * * *",
		"1, * * * *",
		",1 * * * *",
		"1-2-3 * * * *",
		"1/2/3 * * * *",
		"abc * * * *",
		"@unknown",
		"0 0 31 2 *",
		"0 0 31 4 *",
	}

	for _, expr := range invalid {
		if cs, err := ParseCron(expr); err == nil {
			t.Errorf("ParseCron(%q) expected error, got %+v", expr, cs)
		} else if !errors.Is(err, ErrInvalidCron) {
			t.Errorf("ParseCron(%q) error %v should wrap ErrInvalidCron", expr, err)
		}
	}

	var nilCron *CronSchedule
	if got := nilCron.NextAfter(time.Now()); !got.IsZero() {
		t.Fatalf("nil CronSchedule.NextAfter expected zero time, got %v", got)
	}
}
