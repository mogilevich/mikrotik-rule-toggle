package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMigrateAuditEntry(t *testing.T) {
	on, off := true, false
	cases := []struct {
		in   AuditEntry
		want AuditEntry
	}{
		{AuditEntry{Param: "yt", Action: "toggle", Detail: "включён"}, AuditEntry{Param: "yt", Action: "toggle", On: &on}},
		{AuditEntry{Param: "группа video", Action: "toggle", Detail: "выключена"}, AuditEntry{Target: TargetGroup, Param: "video", Action: "toggle", On: &off}},
		{AuditEntry{Param: "yt", Action: "timer", Detail: "+на 1ч 30м"}, AuditEntry{Param: "yt", Action: "timer", Minutes: 90, Extend: true}},
		{AuditEntry{Param: "группа games", Action: "timer", Detail: "на 1 ч"}, AuditEntry{Target: TargetGroup, Param: "games", Action: "timer", Minutes: 60}},
		{AuditEntry{Param: "устройства", Action: "pause", Detail: "пауза 30 мин (2 устр.)"}, AuditEntry{Target: TargetDevices, Action: "pause", Minutes: 30, Count: 2}},
		{AuditEntry{Param: "устройства", Action: "resume", Detail: "пауза снята (2 устр.)"}, AuditEntry{Target: TargetDevices, Action: "resume", Count: 2}},
		{AuditEntry{Param: "пресет homework", Action: "preset", Detail: "применён (3 правил)"}, AuditEntry{Target: TargetPreset, Param: "homework", Action: "preset", Count: 3}},
		{AuditEntry{Param: "шаблоны", Action: "import", Detail: "импортировано 5 сервисов"}, AuditEntry{Target: TargetTemplates, Action: "import", Count: 5}},
		{AuditEntry{Param: "yt", Action: "expired", Detail: "таймер истёк"}, AuditEntry{Param: "yt", Action: "expired"}},
		{AuditEntry{Param: "yt", Action: "weird", Detail: "???"}, AuditEntry{Param: "yt", Action: "weird", Detail: "???"}}, // unknown: keep text
	}
	for _, c := range cases {
		got := migrateAuditEntry(c.in)
		if got.Target != c.want.Target || got.Param != c.want.Param || got.Minutes != c.want.Minutes ||
			got.Extend != c.want.Extend || got.Count != c.want.Count || got.Detail != c.want.Detail ||
			(got.On == nil) != (c.want.On == nil) || (got.On != nil && *got.On != *c.want.On) {
			t.Errorf("migrate(%+v) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestAuditLegacyFileAndStats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.json")
	os.WriteFile(path, []byte(`[{"time":1,"param":"группа video","action":"timer","detail":"на 30 мин"}]`), 0644)
	a := NewAuditLog(path, 100)
	defer a.Flush()
	if e := a.Recent(1)[0]; e.Target != TargetGroup || e.Param != "video" || e.Minutes != 30 || e.Detail != "" {
		t.Fatalf("legacy entry not migrated: %+v", e)
	}
	a.Log(AuditEntry{Param: "video", Action: "timer", Minutes: 15})
	a.Log(AuditEntry{Target: TargetGroup, Param: "video", Action: "timer", Minutes: 60})
	st := a.StatsFiltered(1)
	if p := st.ByParam["video"]; p.TotalTimers != 1 || p.TotalMinutes != 15 || p.Target != "" {
		t.Errorf("param stats: %+v", p)
	}
	if g := st.ByParam["group:video"]; g.TotalTimers != 1 || g.TotalMinutes != 60 || g.Target != TargetGroup || g.ID != "video" {
		t.Errorf("group stats (old entry at t=1 is outside the window): %+v", g)
	}
}
