package main

import (
	"reflect"
	"testing"
)

func TestParseKidSchedule(t *testing.T) {
	got := parseKidSchedule("Eva/bpx/480-1260/480-1260+1320-1380////?/0-1440;bad/x;Eva-Laptop//600-1200/600-1200/600-1200/600-1200/600-1200/0-1440/0-1440")
	if len(got) != 2 {
		t.Fatalf("want 2 entries, got %d: %v", len(got), got)
	}
	eva := got["Eva"]
	if eva.Flags != "p" {
		t.Errorf("flags should keep only d/p, got %q", eva.Flags)
	}
	if !reflect.DeepEqual(eva.Days[0], [][2]int{{480, 1260}}) {
		t.Errorf("mon = %v", eva.Days[0])
	}
	if !reflect.DeepEqual(eva.Days[1], [][2]int{{480, 1260}, {1320, 1380}}) {
		t.Errorf("tue = %v", eva.Days[1])
	}
	if eva.Days[2] == nil || len(eva.Days[2]) != 0 {
		t.Errorf("wed should be empty non-nil (no access), got %#v", eva.Days[2])
	}
	if eva.Days[5] != nil {
		t.Errorf("sat '?' should be nil (unknown), got %v", eva.Days[5])
	}
	if !reflect.DeepEqual(got["Eva-Laptop"].Days[6], [][2]int{{0, 1440}}) {
		t.Errorf("laptop sun = %v", got["Eva-Laptop"].Days[6])
	}
}

func TestParseKidScheduleEmpty(t *testing.T) {
	for _, h := range []string{"-", "", "garbage", "a/b"} {
		got := parseKidSchedule(h)
		if got == nil || len(got) != 0 {
			t.Errorf("%q: want empty non-nil map, got %#v", h, got)
		}
	}
	// duplicate param: last one wins
	got := parseKidSchedule("A//1-2//////;A//3-4//////")
	if !reflect.DeepEqual(got["A"].Days[0], [][2]int{{3, 4}}) {
		t.Errorf("duplicate: %v", got["A"].Days[0])
	}
}

func TestParseDayRanges(t *testing.T) {
	cases := []struct {
		in   string
		want [][2]int
	}{
		{"", [][2]int{}},
		{"0-1440", [][2]int{{0, 1440}}},
		{"1320-120", [][2]int{{1320, 120}}}, // overnight
		{"60-60", nil},                      // zero-length
		{"1440-1440", nil},
		{"0-1441", nil},
		{"-5-10", nil},
		{"abc", nil},
		{"10-20+x", nil},
		{"?", nil},
	}
	for _, c := range cases {
		if got := parseDayRanges(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseDayRanges(%q) = %#v, want %#v", c.in, got, c.want)
		}
	}
}

func TestHeartbeatTouchReplaceAndKeep(t *testing.T) {
	hb := &Heartbeat{}
	hb.Touch(RouterReport{Version: "26", Seen: []string{"a"}, Kids: parseKidSchedule("Eva//1-2//////")})
	// header absent (old script) keeps the previous values
	hb.Touch(RouterReport{Version: "26"})
	info := hb.Info()
	if len(info.SeenParams) != 1 || len(info.KidSchedule) != 1 {
		t.Fatalf("nil report must keep data: %+v", info)
	}
	// explicit "-" clears them
	hb.Touch(RouterReport{Version: "26", Seen: []string{}, Kids: parseKidSchedule("-")})
	info = hb.Info()
	if len(info.SeenParams) != 0 || len(info.KidSchedule) != 0 {
		t.Fatalf("empty report must clear data: %+v", info)
	}
}
