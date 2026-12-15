package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestApp(t *testing.T) *app {
	t.Helper()
	dir := t.TempDir()
	store, err := NewStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	a := &app{store: store, audit: NewAuditLog(filepath.Join(dir, "audit.json"), 100), hb: &Heartbeat{}}
	t.Cleanup(a.audit.Flush)
	return a
}

func routerGet(a *app, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/state", nil)
	req.Header.Set("User-Agent", "Mikrotik/7.x Fetch")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	a.routes().ServeHTTP(rec, req)
	return rec
}

// The router finds `"<name>"` by substring and reads the next "enabled":
// descriptions/groups/kinds must not reach it.
func TestRouterViewOnlyEnabled(t *testing.T) {
	a := newTestApp(t)
	a.store.AddParam("twitch", "valorant", KindService, "video")
	a.store.AddParam("video", "", KindService, "")
	a.store.SetParam("video", true)
	body := routerGet(a, nil).Body.String()
	for _, leak := range []string{"description", "valorant", `"kind"`, `"group"`, "groups", "presets"} {
		if strings.Contains(body, leak) {
			t.Errorf("router view leaks %s: %s", leak, body)
		}
	}
	var resp struct {
		Params map[string]map[string]bool `json:"params"`
	}
	json.Unmarshal([]byte(body), &resp)
	if !resp.Params["video"]["enabled"] || resp.Params["twitch"]["enabled"] {
		t.Errorf("wrong states: %s", body)
	}
}

func TestRouterReportHeaders(t *testing.T) {
	a := newTestApp(t)
	routerGet(a, map[string]string{"X-Script-Version": "26", "X-Seen-Params": "a;b", "X-Kid-Schedule": "Eva//1-2//////"})
	info := a.hb.Info()
	if len(info.SeenParams) != 2 || len(info.KidSchedule) != 1 {
		t.Fatalf("headers not recorded: %+v", info)
	}
	routerGet(a, map[string]string{"X-Script-Version": "26", "X-Seen-Params": "-", "X-Kid-Schedule": "-"})
	info = a.hb.Info()
	if len(info.SeenParams) != 0 || len(info.KidSchedule) != 0 {
		t.Fatalf("\"-\" must clear: %+v", info)
	}
}

func TestRouterFetchRestoresExpiredFirst(t *testing.T) {
	a := newTestApp(t)
	a.store.AddParam("yt", "", KindService, "")
	a.store.SetParam("yt", true)
	a.store.TempRelease("yt", time.Minute)
	a.store.ActivatePendingTimers()
	// force expiry
	a.store.mu.Lock()
	p := a.store.data.Params["yt"]
	past := time.Now().Unix() - 1
	p.DisabledUntil = &past
	a.store.data.Params["yt"] = p
	a.store.mu.Unlock()
	if !strings.Contains(routerGet(a, nil).Body.String(), `"yt":{"enabled":true}`) {
		t.Error("router must get the restored (blocked) state")
	}
}

func TestNameValidation(t *testing.T) {
	a := newTestApp(t)
	for name, want := range map[string]int{
		"Eva-Laptop": 200, "yt_1.2": 200,
		"Eva's": 400, `x");alert(1)//`: 400, "a,b": 400, "a b": 400, "": 400,
		"params": 400, "enabled": 400, "_temp-block": 400, strings.Repeat("a", 65): 400,
	} {
		body, _ := json.Marshal(map[string]string{"name": name})
		req := httptest.NewRequest("POST", "/api/params", strings.NewReader(string(body)))
		rec := httptest.NewRecorder()
		a.routes().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("name %q: code %d, want %d", name, rec.Code, want)
		}
	}
}

func TestTimerMinutesCap(t *testing.T) {
	a := newTestApp(t)
	a.store.AddParam("yt", "", KindService, "")
	for minutes, want := range map[int]int{0: 400, -1: 400, maxTimerMinutes + 1: 400, 1 << 40: 400, 30: 200} {
		body, _ := json.Marshal(map[string]any{"name": "yt", "minutes": minutes})
		req := httptest.NewRequest("POST", "/api/timer", strings.NewReader(string(body)))
		rec := httptest.NewRecorder()
		a.routes().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("minutes %d: code %d, want %d", minutes, rec.Code, want)
		}
	}
}

// Timer extensions must not mutate pointers shared with GetState snapshots
// (run with -race).
func TestTimerExtendNoRace(t *testing.T) {
	a := newTestApp(t)
	a.store.AddParam("yt", "", KindService, "")
	a.store.SetParam("yt", true)
	a.store.TempRelease("yt", time.Minute)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			json.Marshal(a.store.GetState())
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			a.store.TempRelease("yt", time.Minute)
			if i == 100 {
				a.store.ActivatePendingTimers()
			}
		}
	}()
	wg.Wait()
}

func TestCorruptStateIsKept(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	os.WriteFile(path, []byte("{broken"), 0644)
	s, err := NewStore(path)
	if err != nil {
		t.Fatalf("corrupt state must not be fatal: %v", err)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Error("corrupt file should be kept as .bak")
	}
	s.AddParam("x", "", "", "") // must not panic on nil maps
	os.WriteFile(path, []byte(`{"params":null}`), 0644)
	s, _ = NewStore(path)
	s.AddParam("y", "", "", "")
}

func TestDeployableScriptVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.rsc")
	os.WriteFile(path, []byte(":local url \"http://10.0.0.5:8080/api/state\"\n:local scriptVersion \"26\"\n"), 0644)
	if v := deployableScriptVersion(path, "abc-123"); v != "26" {
		t.Errorf("got %q", v)
	}
	if v := deployableScriptVersion(path, `bad"token`); v != "" {
		t.Errorf("unsafe token must disable updates, got %q", v)
	}
	os.WriteFile(path, []byte(":local url \"http://your-server:8080/api/state\"\n:local scriptVersion \"26\"\n"), 0644)
	if v := deployableScriptVersion(path, ""); v != "" {
		t.Errorf("placeholder must disable updates, got %q", v)
	}
}

