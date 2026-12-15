package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

func withAuth(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if r.Header.Get("Authorization") != "Bearer "+token {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// limitBody caps request bodies; all API payloads are tiny JSON objects.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (a *app) writeState(w http.ResponseWriter) {
	writeJSON(w, a.store.GetState())
}

// decode reads a JSON body into v, answering 400 on failure.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	return true
}

// validName restricts param names and group ids. Names travel into
// RouterOS rule tags, http headers (comma = separator) and inline JS in the
// UI, and the router finds them by substring search in the state JSON.
var validName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// reservedNames would collide with keys of the router JSON or with the
// script's internal hook tags.
var reservedNames = map[string]bool{
	"params": true, "enabled": true, "templates_hash": true, "script_update": true,
	"_temp-block": true,
}

func checkName(w http.ResponseWriter, name string) bool {
	if !validName.MatchString(name) || reservedNames[name] {
		http.Error(w, "invalid name: use 1-64 of A-Z a-z 0-9 _ . - (reserved names not allowed)", http.StatusBadRequest)
		return false
	}
	return true
}

// maxTimerMinutes caps timers (7 days) so durations never overflow.
const maxTimerMinutes = 7 * 24 * 60

func checkMinutes(w http.ResponseWriter, minutes int) bool {
	if minutes <= 0 || minutes > maxTimerMinutes {
		http.Error(w, fmt.Sprintf("minutes must be 1..%d", maxTimerMinutes), http.StatusBadRequest)
		return false
	}
	return true
}

// RouterReport is what the router script tells about itself in headers.
type RouterReport struct {
	Version string
	Seen    []string               // nil = header absent (old script)
	Kids    map[string]KidSchedule // nil = header absent (old script)
}

// parseRouterReport decodes the router's request headers. "-" is the
// explicit "nothing found" value (clears stale data on the server).
func parseRouterReport(r *http.Request) RouterReport {
	rep := RouterReport{Version: r.Header.Get("X-Script-Version")}
	// ";"-separated: commas are header separators in RouterOS http-header-field
	if h := r.Header.Get("X-Seen-Params"); h == "-" {
		rep.Seen = []string{}
	} else if h != "" {
		rep.Seen = strings.Split(h, ";")
	}
	if h := r.Header.Get("X-Kid-Schedule"); h != "" {
		rep.Kids = parseKidSchedule(h)
	}
	return rep
}

func isRouter(r *http.Request) bool {
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	return strings.Contains(ua, "mikrotik") || strings.Contains(ua, "routeros")
}

// routerParam is the only per-param field the router reads.
type routerParam struct {
	Enabled bool `json:"enabled"`
}

func (a *app) handleGetState(w http.ResponseWriter, r *http.Request) {
	if !isRouter(r) {
		a.writeState(w)
		return
	}
	a.hb.Touch(parseRouterReport(r))
	a.restoreExpired() // never hand the router a state whose timer already ran out
	a.store.ActivatePendingTimers()
	// Router view: name -> enabled only. The .rsc parser finds `"<name>"`
	// by substring and reads the next "enabled", so no other string values
	// (descriptions, groups, kinds) may appear in front of it; params go
	// first so lookups never land on the trailing fields.
	params := a.store.GetState().Params
	rp := make(map[string]routerParam, len(params))
	for k, p := range params {
		rp[k] = routerParam{p.Enabled}
	}
	writeJSON(w, struct {
		Params        map[string]routerParam `json:"params"`
		TemplatesHash string                 `json:"templates_hash,omitempty"`
		ScriptUpdate  bool                   `json:"script_update,omitempty"`
	}{rp, templatesHash(importedTemplates(params)), a.hb.IsScriptOutdated()})
}

func onOff(enabled bool, on, off string) string {
	if enabled {
		return on
	}
	return off
}

func (a *app) handleSetState(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	if !a.store.SetParam(req.Name, req.Enabled) {
		http.Error(w, "param not found", http.StatusNotFound)
		return
	}
	a.audit.Add(req.Name, "toggle", onOff(req.Enabled, "включён", "выключен"))
	a.writeState(w)
}

func (a *app) handleSetGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	if a.store.SetGroup(req.Name, req.Enabled) == 0 {
		http.Error(w, "group is empty or not found", http.StatusNotFound)
		return
	}
	a.audit.Add("группа "+req.Name, "toggle", onOff(req.Enabled, "включена", "выключена"))
	a.writeState(w)
}

func (a *app) handleTimer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string `json:"name,omitempty"`
		Group   string `json:"group,omitempty"`
		Minutes int    `json:"minutes"`
	}
	if !decode(w, r, &req) {
		return
	}
	if (req.Name == "") == (req.Group == "") {
		http.Error(w, "either name or group is required", http.StatusBadRequest)
		return
	}
	if !checkMinutes(w, req.Minutes) {
		return
	}
	dur := time.Duration(req.Minutes) * time.Minute
	if req.Group != "" {
		if a.store.TempReleaseGroup(req.Group, dur) == 0 {
			http.Error(w, "group is empty or not found", http.StatusNotFound)
			return
		}
		a.audit.Add("группа "+req.Group, "timer", formatDuration(req.Minutes))
	} else {
		found, extended := a.store.TempRelease(req.Name, dur)
		if !found {
			http.Error(w, "param not found", http.StatusNotFound)
			return
		}
		a.audit.Add(req.Name, "timer", onOff(extended, "+", "")+formatDuration(req.Minutes))
	}
	a.writeState(w)
}

func (a *app) handlePause(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Minutes int `json:"minutes"`
	}
	if !decode(w, r, &req) || !checkMinutes(w, req.Minutes) {
		return
	}
	paused := a.store.PauseDevices(time.Duration(req.Minutes) * time.Minute)
	if len(paused) > 0 {
		a.audit.Add("устройства", "pause", fmt.Sprintf("пауза %s (%d устр.)", strings.TrimPrefix(formatDuration(req.Minutes), "на "), len(paused)))
	}
	a.writeState(w)
}

func (a *app) handleResume(w http.ResponseWriter, r *http.Request) {
	resumed := a.store.ResumeDevices()
	if len(resumed) > 0 {
		a.audit.Add("устройства", "resume", fmt.Sprintf("пауза снята (%d устр.)", len(resumed)))
	}
	a.writeState(w)
}

func (a *app) handleApplyPreset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &req) {
		return
	}
	found, count := a.store.ApplyPreset(req.Name)
	if !found {
		http.Error(w, "preset not found", http.StatusNotFound)
		return
	}
	a.audit.Add("пресет "+req.Name, "preset", fmt.Sprintf("применён (%d правил)", count))
	a.writeState(w)
}

func formatDuration(minutes int) string {
	switch {
	case minutes < 60:
		return fmt.Sprintf("на %d мин", minutes)
	case minutes%60 == 0:
		return fmt.Sprintf("на %d ч", minutes/60)
	default:
		return fmt.Sprintf("на %dч %dм", minutes/60, minutes%60)
	}
}

func (a *app) handleAddParam(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Kind        string `json:"kind,omitempty"`
		Group       string `json:"group,omitempty"`
		Inverted    bool   `json:"inverted,omitempty"` // pre-kind clients
	}
	if !decode(w, r, &req) || !checkName(w, req.Name) {
		return
	}
	if req.Kind == "" && req.Inverted {
		req.Kind = KindDevice
	}
	a.store.AddParam(req.Name, req.Description, req.Kind, req.Group)
	a.audit.Add(req.Name, "add", "создан")
	a.writeState(w)
}

func (a *app) handleDeleteParam(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" {
		http.Error(w, "name query param is required", http.StatusBadRequest)
		return
	}
	if !a.store.DeleteParam(name) {
		http.Error(w, "param not found", http.StatusNotFound)
		return
	}
	a.audit.Add(name, "delete", "удалён")
	a.writeState(w)
}

// handleGetTemplates returns the catalog with per-item imported status.
func (a *app) handleGetTemplates(w http.ResponseWriter, r *http.Request) {
	params := a.store.GetState().Params
	type tplInfo struct {
		ServiceTemplate
		Imported bool `json:"imported"`
	}
	out := make([]tplInfo, 0, len(templateCatalog))
	for _, t := range templateCatalog {
		_, imported := params[t.ID]
		out = append(out, tplInfo{t, imported})
	}
	writeJSON(w, out)
}

// handleImportTemplates creates params for the selected templates (empty
// ids = all). Existing params keep their state (AddParam re-classifies).
func (a *app) handleImportTemplates(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decode(w, r, &req) {
		return
	}
	templates := selectTemplates(req.IDs)
	if len(templates) == 0 {
		http.Error(w, "no matching templates", http.StatusNotFound)
		return
	}
	for _, t := range templates {
		a.store.AddParam(t.ID, t.Title, KindService, t.Group)
	}
	a.audit.Add("шаблоны", "import", fmt.Sprintf("импортировано %d сервисов", len(templates)))
	a.writeState(w)
}

// handleTemplatesRsc serves the RouterOS import script.
// ?imported=1 — only templates imported into the app (router auto-import),
// ?ids=a,b,c — explicit filter, otherwise the whole catalog.
func (a *app) handleTemplatesRsc(w http.ResponseWriter, r *http.Request) {
	var templates []ServiceTemplate
	if r.URL.Query().Get("imported") != "" {
		templates = importedTemplates(a.store.GetState().Params)
	} else {
		var ids []string
		if q := r.URL.Query().Get("ids"); q != "" {
			ids = strings.Split(q, ",")
		}
		templates = selectTemplates(ids)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprint(w, renderTemplatesRsc(templates))
}

func (a *app) handleAddGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if !decode(w, r, &req) || !checkName(w, req.ID) {
		return
	}
	a.store.AddGroup(req.ID, req.Title)
	a.writeState(w)
}

func (a *app) handleDeleteGroup(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "id query param is required", http.StatusBadRequest)
		return
	}
	if !a.store.DeleteGroup(id) {
		http.Error(w, "group not found or not empty", http.StatusConflict)
		return
	}
	a.writeState(w)
}
