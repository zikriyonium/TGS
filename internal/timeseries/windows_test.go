package timeseries

import (
	"testing"
	"time"
)

func TestHourWindow(t *testing.T) {
	// 10:15 UTC is 15:45 IST, so the IST hour is 15:00 to 16:00 IST.
	start, end := HourWindow(time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC))
	wantStart := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	wantEnd := time.Date(2026, 12, 3, 10, 30, 0, 0, time.UTC)
	if !start.Equal(wantStart) || !end.Equal(wantEnd) {
		t.Fatalf("HourWindow() = %v, %v; want %v, %v", start, end, wantStart, wantEnd)
	}
	if start.Location() != time.UTC || end.Location() != time.UTC {
		t.Fatal("HourWindow() must return UTC times")
	}
}

func TestHourWindowBoundaries(t *testing.T) {
	boundary := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)

	start, _ := HourWindow(boundary)
	if !start.Equal(boundary) {
		t.Errorf("a time exactly on the boundary starts its own window, got %v", start)
	}

	start, end := HourWindow(boundary.Add(-time.Second))
	if !start.Equal(boundary.Add(-time.Hour)) || !end.Equal(boundary) {
		t.Errorf("one second earlier belongs to the previous window, got %v, %v", start, end)
	}
}

func TestHourWindowIgnoresInputZone(t *testing.T) {
	utc := time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC)
	other := utc.In(time.FixedZone("X", -5*3600))

	s1, e1 := HourWindow(utc)
	s2, e2 := HourWindow(other)
	if !s1.Equal(s2) || !e1.Equal(e2) {
		t.Fatalf("results depend on the zone of the input: %v %v vs %v %v", s1, e1, s2, e2)
	}
}

func TestDayWindow(t *testing.T) {
	start, end := DayWindow(time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC))
	wantStart := time.Date(2026, 12, 2, 18, 30, 0, 0, time.UTC)
	wantEnd := time.Date(2026, 12, 3, 18, 30, 0, 0, time.UTC)
	if !start.Equal(wantStart) || !end.Equal(wantEnd) {
		t.Fatalf("DayWindow() = %v, %v; want %v, %v", start, end, wantStart, wantEnd)
	}

	start, _ = DayWindow(wantStart)
	if !start.Equal(wantStart) {
		t.Errorf("IST midnight starts its own day, got %v", start)
	}
	start, end = DayWindow(wantStart.Add(-time.Second))
	if !start.Equal(wantStart.Add(-24*time.Hour)) || !end.Equal(wantStart) {
		t.Errorf("one second before IST midnight belongs to the previous day, got %v, %v", start, end)
	}
}

func TestDayIsMadeOf24Hours(t *testing.T) {
	dayStart, dayEnd := DayWindow(time.Date(2026, 12, 3, 10, 15, 0, 0, time.UTC))

	cursor := dayStart
	hours := 0
	for cursor.Before(dayEnd) {
		s, e := HourWindow(cursor)
		if !s.Equal(cursor) {
			t.Fatalf("hour %d starts at %v, want %v", hours, s, cursor)
		}
		cursor = e
		hours++
	}
	if hours != 24 || !cursor.Equal(dayEnd) {
		t.Fatalf("a day must tile into exactly 24 hours, got %d ending at %v", hours, cursor)
	}
}

func TestIsWindow(t *testing.T) {
	hs := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	if !IsHourWindow(hs, hs.Add(time.Hour)) {
		t.Error("IST hour should be recognised")
	}
	if IsHourWindow(hs.Add(30*time.Minute), hs.Add(90*time.Minute)) {
		t.Error("a UTC-aligned hour is not an IST hour")
	}
	if IsHourWindow(hs, hs.Add(30*time.Minute)) {
		t.Error("a half-hour window is not an hour window")
	}

	ds := time.Date(2026, 12, 2, 18, 30, 0, 0, time.UTC)
	if !IsDayWindow(ds, ds.Add(24*time.Hour)) {
		t.Error("IST day should be recognised")
	}
	if IsDayWindow(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)) {
		t.Error("a UTC day is not an IST day")
	}
	if IsDayWindow(ds, ds.Add(23*time.Hour)) {
		t.Error("a 23-hour window is not a day window")
	}
}
