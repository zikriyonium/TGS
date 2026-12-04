// Package timeseries holds the time-series storage contract, the retention
// rules and the aggregation service of TANZIL GEO SENTINEL.
package timeseries

import "time"

// istZone is India Standard Time, UTC+05:30. India has no daylight saving
// time, so a fixed offset is exact and needs no time zone database.
var istZone = time.FixedZone("Asia/Kolkata", 5*3600+30*60)

// HourWindow returns the IST hour [start, end) that contains t, in UTC. IST
// hours begin at minute 30 of the UTC hour.
//
// time.Time.Truncate is deliberately not used: it truncates relative to UTC,
// which would give UTC hours instead of IST hours.
func HourWindow(t time.Time) (start, end time.Time) {
	l := t.In(istZone)
	s := time.Date(l.Year(), l.Month(), l.Day(), l.Hour(), 0, 0, 0, istZone)
	return s.UTC(), s.Add(time.Hour).UTC()
}

// DayWindow returns the IST calendar day [start, end) that contains t, in UTC.
func DayWindow(t time.Time) (start, end time.Time) {
	l := t.In(istZone)
	s := time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, istZone)
	return s.UTC(), s.Add(24 * time.Hour).UTC()
}

// IsHourWindow reports whether [start, end) is exactly one IST hour.
func IsHourWindow(start, end time.Time) bool {
	s, e := HourWindow(start)
	return start.Equal(s) && end.Equal(e)
}

// IsDayWindow reports whether [start, end) is exactly one IST day.
func IsDayWindow(start, end time.Time) bool {
	s, e := DayWindow(start)
	return start.Equal(s) && end.Equal(e)
}
