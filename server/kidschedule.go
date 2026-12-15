package main

import (
	"strconv"
	"strings"
	"time"
)

// KidSchedule is the kid-control schedule of one device param as reported
// by the router in the X-Kid-Schedule header.
type KidSchedule struct {
	// Router-side flags: d = rule disabled, p = paused.
	Flags string `json:"flags,omitempty"`
	// Days mon..sun; each day is a list of allowed [startMin, endMin)
	// windows (minutes since midnight, end may be < start for overnight).
	// Empty list = no access that day, nil (JSON null) = unparseable.
	Days [7][][2]int `json:"days"`
}

// parseKidSchedule decodes "<param>/<flags>/<mon>/.../<sun>" entries
// joined by ";"; a day is "<start>-<end>" ranges joined by "+", "" = no
// access, "?" = unknown. "-" (no hook:* kid-control users) and malformed
// entries yield no entries; the result is never nil.
func parseKidSchedule(h string) map[string]KidSchedule {
	out := map[string]KidSchedule{}
	for _, entry := range strings.Split(h, ";") {
		f := strings.Split(strings.TrimSpace(entry), "/")
		if len(f) != 9 || f[0] == "" {
			continue
		}
		ks := KidSchedule{Flags: keepRunes(f[1], "dp")}
		for d := 0; d < 7; d++ {
			ks.Days[d] = parseDayRanges(f[d+2])
		}
		out[f[0]] = ks
	}
	return out
}

func parseDayRanges(s string) [][2]int {
	ranges := [][2]int{}
	if s == "" {
		return ranges
	}
	for _, part := range strings.Split(s, "+") {
		a, b, ok := strings.Cut(part, "-")
		if !ok {
			return nil
		}
		start, err1 := strconv.Atoi(a)
		end, err2 := strconv.Atoi(b)
		// end < start is an overnight window; start == end is meaningless
		if err1 != nil || err2 != nil || start < 0 || start >= 1440 || end < 0 || end > 1440 || start == end {
			return nil
		}
		ranges = append(ranges, [2]int{start, end})
	}
	return ranges
}

// keepRunes drops every rune of s not in allowed.
func keepRunes(s, allowed string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(allowed, r) {
			return r
		}
		return -1
	}, s)
}

// RouterClock is the router's local wall clock at the time of a fetch.
type RouterClock struct {
	Dow int `json:"dow"` // day of week, monday = 0 (kid-control day order)
	Min int `json:"min"` // minutes since local midnight
}

// parseRouterClock decodes X-Router-Clock "<date>/<hour>/<minute>", date as
// RouterOS prints it: "2026-12-15" (7.10+) or "dec/15/2026" (older).
func parseRouterClock(h string) (RouterClock, bool) {
	f := strings.Split(h, "/")
	if len(f) < 3 {
		return RouterClock{}, false
	}
	hour, err1 := strconv.Atoi(f[len(f)-2])
	minute, err2 := strconv.Atoi(f[len(f)-1])
	if err1 != nil || err2 != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return RouterClock{}, false
	}
	date := strings.Join(f[:len(f)-2], "/")
	var day time.Time
	var err error
	if day, err = time.Parse("2006-01-02", date); err != nil {
		if day, err = time.Parse("Jan/02/2006", date); err != nil {
			return RouterClock{}, false
		}
	}
	return RouterClock{Dow: (int(day.Weekday()) + 6) % 7, Min: hour*60 + minute}, true
}

// advance returns the clock moved forward by d (wrapping days).
func (c RouterClock) advance(d time.Duration) RouterClock {
	total := c.Min + int(d/time.Minute)
	c.Dow = (c.Dow + total/1440) % 7
	c.Min = total % 1440
	return c
}
