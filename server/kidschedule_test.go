package main

import (
	"reflect"
	"testing"
)

func TestParseKidSchedule(t *testing.T) {
	got := parseKidSchedule("Eva/b/480-1260/480-1260+1320-1380////?/0-1440;bad/x;Eva-Laptop//600-1200/600-1200/600-1200/600-1200/600-1200/0-1440/0-1440")
	if len(got) != 2 {
		t.Fatalf("want 2 entries, got %d: %v", len(got), got)
	}
	eva := got["Eva"]
	if eva.Flags != "b" {
		t.Errorf("flags = %q", eva.Flags)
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
