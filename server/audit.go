package main

import (
	"encoding/json"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Audit targets (what Param refers to). Empty = a single param.
const (
	TargetParam     = ""
	TargetGroup     = "group"
	TargetPreset    = "preset"
	TargetDevices   = "devices"   // all device params (pause/resume), Param empty
	TargetTemplates = "templates" // template import, Param empty
)

// AuditEntry is machine-readable: the UI builds the (localized) text.
type AuditEntry struct {
	Time    int64  `json:"time"`              // unix timestamp
	Target  string `json:"target,omitempty"`  // Target* constant
	Param   string `json:"param"`             // param name / group id / preset id
	Action  string `json:"action"`            // toggle, timer, expired, add, delete, pause, resume, preset, import
	On      *bool  `json:"on,omitempty"`      // toggle: new enabled value
	Minutes int    `json:"minutes,omitempty"` // timer / pause duration
	Extend  bool   `json:"extend,omitempty"`  // timer: extended an existing timer
	Count   int    `json:"count,omitempty"`   // pause/resume/preset/import: affected items
	Detail  string `json:"detail,omitempty"`  // legacy free text, kept only if it could not be converted
}

type AuditLog struct {
	mu      sync.RWMutex
	path    string
	entries []AuditEntry
	maxSize int
	dirty   bool
	done    chan struct{}
}

func NewAuditLog(path string, maxSize int) *AuditLog {
	a := &AuditLog{
		path:    path,
		maxSize: maxSize,
		done:    make(chan struct{}),
	}
	if raw, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(raw, &a.entries); err != nil {
			// Keep the broken file instead of overwriting it on the next flush
			log.Printf("ERROR: %s is corrupt (%v), moved to %s.bak", path, err, path)
			os.Rename(path, path+".bak")
			a.entries = nil
		}
	}
	for i := range a.entries {
		if a.entries[i].Detail != "" {
			a.entries[i] = migrateAuditEntry(a.entries[i])
			a.dirty = true
		}
	}
	go a.flushLoop()
	return a
}

func (a *AuditLog) flushLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			a.mu.Lock()
			if a.dirty {
				a.save()
				a.dirty = false
			}
			a.mu.Unlock()
		case <-a.done:
			return
		}
	}
}

// Flush writes pending entries to disk and stops the background loop.
func (a *AuditLog) Flush() {
	close(a.done)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dirty {
		a.save()
		a.dirty = false
	}
}

// Log appends an entry stamped with the current time.
func (a *AuditLog) Log(e AuditEntry) {
	e.Time = time.Now().Unix()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, e)
	if len(a.entries) > a.maxSize {
		a.entries = a.entries[len(a.entries)-a.maxSize:]
	}
	a.dirty = true
}

func (a *AuditLog) Recent(n int) []AuditEntry {
	a.mu.RLock()
	defer a.mu.RUnlock()
	n = min(n, len(a.entries))
	result := make([]AuditEntry, n)
	for i := 0; i < n; i++ {
		result[i] = a.entries[len(a.entries)-1-i]
	}
	return result
}

// statsKey identifies what an entry is about in the stats maps:
// the param name, or "<target>:<id>" for groups/presets/devices/templates.
func (e AuditEntry) statsKey() string {
	if e.Target == TargetParam {
		return e.Param
	}
	return e.Target + ":" + e.Param
}

type ParamStats struct {
	Toggles  int            `json:"toggles"`
	Timers   int            `json:"timers"`
	Expired  int            `json:"expired"`
	LastUsed *int64         `json:"last_used"`
	TopTimer map[string]int `json:"top_timer"` // minutes -> count
}

type Stats struct {
	Total   int                   `json:"total"`
	ByParam map[string]ParamStats `json:"by_param"`
}

func (a *AuditLog) Stats() Stats {
	a.mu.RLock()
	defer a.mu.RUnlock()

	s := Stats{
		Total:   len(a.entries),
		ByParam: make(map[string]ParamStats),
	}
	for _, e := range a.entries {
		key := e.statsKey()
		ps := s.ByParam[key]
		if ps.TopTimer == nil {
			ps.TopTimer = make(map[string]int)
		}
		t := e.Time
		ps.LastUsed = &t
		switch e.Action {
		case "toggle":
			ps.Toggles++
		case "timer":
			ps.Timers++
			ps.TopTimer[strconv.Itoa(e.Minutes)]++
		case "expired":
			ps.Expired++
		}
		s.ByParam[key] = ps
	}
	return s
}

// DailyCount holds timer count for a single day.
type DailyCount struct {
	Date  string `json:"date"` // "2006-01-02"
	Count int    `json:"count"`
}

// ParamDaily holds daily timer usage + total minutes for a param or group.
type ParamDaily struct {
	Target       string       `json:"target,omitempty"` // TargetParam or TargetGroup
	ID           string       `json:"id"`               // param name / group id
	Days         []DailyCount `json:"days"`
	TotalTimers  int          `json:"total_timers"`
	TotalMinutes int          `json:"total_minutes"` // sum of timer durations
}

// FilteredStats is the response for the analytics endpoint, keyed by statsKey.
type FilteredStats struct {
	ByParam map[string]ParamDaily `json:"by_param"`
}

// StatsFiltered returns daily timer breakdown for the last N calendar days.
func (a *AuditLog) StatsFiltered(days int) FilteredStats {
	a.mu.RLock()
	defer a.mu.RUnlock()

	now := time.Now()
	loc := now.Location()
	// Calendar-day window matching the bars: local midnight of the first day
	y, m, d := now.AddDate(0, 0, -(days - 1)).Date()
	cutoff := time.Date(y, m, d, 0, 0, 0, 0, loc).Unix()

	dayList := make([]string, days)
	for i := range dayList {
		dayList[i] = now.AddDate(0, 0, -(days - 1 - i)).Format("2006-01-02")
	}
	dayIndex := make(map[string]int, days)
	for i, d := range dayList {
		dayIndex[d] = i
	}

	result := FilteredStats{ByParam: make(map[string]ParamDaily)}
	for _, e := range a.entries {
		if e.Time < cutoff || e.Action != "timer" {
			continue
		}
		i, ok := dayIndex[time.Unix(e.Time, 0).In(loc).Format("2006-01-02")]
		if !ok {
			continue
		}
		key := e.statsKey()
		pd, seen := result.ByParam[key]
		if !seen {
			pd = ParamDaily{Target: e.Target, ID: e.Param, Days: make([]DailyCount, days)}
			for j, d := range dayList {
				pd.Days[j].Date = d
			}
		}
		pd.Days[i].Count++
		pd.TotalTimers++
		pd.TotalMinutes += e.Minutes
		result.ByParam[key] = pd
	}
	return result
}

// migrateAuditEntry converts a legacy entry (Russian free-text Detail,
// "группа x" / "пресет x" / "устройства" / "шаблоны" in Param) into the
// structured form. Detail is dropped once it is fully represented.
func migrateAuditEntry(e AuditEntry) AuditEntry {
	switch {
	case strings.HasPrefix(e.Param, "группа "):
		e.Target, e.Param = TargetGroup, strings.TrimPrefix(e.Param, "группа ")
	case strings.HasPrefix(e.Param, "пресет "):
		e.Target, e.Param = TargetPreset, strings.TrimPrefix(e.Param, "пресет ")
	case e.Param == "устройства":
		e.Target, e.Param = TargetDevices, ""
	case e.Param == "шаблоны":
		e.Target, e.Param = TargetTemplates, ""
	}
	detail := e.Detail
	ok := true
	switch e.Action {
	case "toggle":
		on := strings.HasPrefix(detail, "включ")
		if !on && !strings.HasPrefix(detail, "выключ") {
			ok = false
		}
		e.On = &on
	case "timer":
		e.Extend = strings.HasPrefix(detail, "+")
		e.Minutes = parseMinutes(detail)
		ok = e.Minutes > 0
	case "pause": // "пауза 30 мин (2 устр.)"
		dur, cnt, _ := strings.Cut(detail, "(")
		e.Minutes, e.Count = parseMinutes(dur), parseMinutes(cnt)
		ok = e.Minutes > 0
	case "resume", "preset", "import": // "(2 устр.)", "применён (3 правил)", "импортировано 5 сервисов"
		e.Count = parseMinutes(detail)
	case "expired", "add", "delete":
	default:
		ok = false
	}
	if ok {
		e.Detail = ""
	}
	return e
}

// parseMinutes extracts minutes from legacy text like "на 30 мин",
// "+на 1ч", "на 1ч 30м"; for text without "ч" it returns the plain number.
func parseMinutes(s string) int {
	total, num := 0, 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			num = num*10 + int(r-'0')
		} else if r == 'ч' {
			total += num * 60
			num = 0
		}
	}
	return total + num
}

// save writes to disk. Must be called with mu held.
func (a *AuditLog) save() {
	raw, err := json.MarshalIndent(a.entries, "", "  ")
	if err != nil {
		log.Printf("ERROR: failed to marshal audit log: %v", err)
		return
	}
	if err := writeFileAtomic(a.path, raw); err != nil {
		log.Printf("ERROR: failed to write %s: %v", a.path, err)
	}
}
