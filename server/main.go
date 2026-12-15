package main

import (
	"context"
	"embed"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed static
var staticFiles embed.FS

// Heartbeat tracks when MikroTik last fetched state and what it reported.
type Heartbeat struct {
	mu            sync.RWMutex
	lastSeen      time.Time
	routerVersion string                 // script version reported by router
	serverVersion string                 // script version extracted from .rsc on server ("" = never signal updates)
	seenParams    []string               // hook tags the router found last cycle (X-Seen-Params)
	kidSchedule   map[string]KidSchedule // kid-control schedules (X-Kid-Schedule)
	routerClock   *RouterClock           // router wall clock at lastSeen (X-Router-Clock)
}

// Touch records a router fetch. Nil Seen/Kids mean "not reported" (older
// script) and keep the previous value; empty non-nil values clear it.
// Both are replaced wholesale and never mutated, so Info can share them.
func (h *Heartbeat) Touch(rep RouterReport) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastSeen = time.Now()
	h.routerVersion = rep.Version
	if rep.Seen != nil {
		h.seenParams = rep.Seen
	}
	if rep.Kids != nil {
		h.kidSchedule = rep.Kids
	}
	h.routerClock = rep.Clock // nil when not reported: the UI falls back to its own clock
}

type heartbeatResponse struct {
	LastSeen       *int64                 `json:"last_seen"`                 // unix timestamp, nil = never
	AgeSec         int                    `json:"age_sec"`                   // seconds since last seen
	ScriptOutdated bool                   `json:"script_outdated,omitempty"` // true if router script != server script
	SeenParams     []string               `json:"seen_params,omitempty"`     // hook tags present on the router
	KidSchedule    map[string]KidSchedule `json:"kid_schedule,omitempty"`    // device param -> router schedule
	RouterClock    *RouterClock           `json:"router_clock,omitempty"`    // router local day/minute NOW (advanced since lastSeen)
}

func (h *Heartbeat) Info() heartbeatResponse {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.lastSeen.IsZero() {
		return heartbeatResponse{}
	}
	ts := h.lastSeen.Unix()
	var clock *RouterClock
	if h.routerClock != nil {
		c := h.routerClock.advance(time.Since(h.lastSeen))
		clock = &c
	}
	return heartbeatResponse{
		RouterClock:    clock,
		LastSeen:       &ts,
		AgeSec:         int(time.Since(h.lastSeen).Seconds()),
		ScriptOutdated: h.outdatedLocked(),
		SeenParams:     h.seenParams,
		KidSchedule:    h.kidSchedule,
	}
}

func (h *Heartbeat) IsScriptOutdated() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.outdatedLocked()
}

func (h *Heartbeat) outdatedLocked() bool {
	return h.serverVersion != "" && h.routerVersion != h.serverVersion
}

// app bundles the shared dependencies of all handlers.
type app struct {
	store *Store
	audit *AuditLog
	hb    *Heartbeat
}

// scriptPath is where the container keeps the router script (entrypoint.sh
// substitutes HOST_IP/AUTH_TOKEN in it). SCRIPT_PATH overrides for local runs.
var scriptPath = envOrDefault("SCRIPT_PATH", "/mikrotik/remote-hook.rsc")

func main() {
	listenAddr := envOrDefault("LISTEN_ADDR", ":8080")
	dataDir := envOrDefault("DATA_DIR", "./data")
	authToken := os.Getenv("AUTH_TOKEN")

	if err := os.MkdirAll(dataDir, 0755); err != nil {
		log.Fatal(err)
	}

	store, err := NewStore(filepath.Join(dataDir, "state.json"))
	if err != nil {
		log.Fatal(err)
	}

	a := &app{
		store: store,
		audit: NewAuditLog(filepath.Join(dataDir, "audit.json"), 2000),
		hb:    &Heartbeat{serverVersion: deployableScriptVersion(scriptPath, authToken)},
	}

	// Background ticker: revert params whose timer has expired
	// (router fetches also restore first, see handleGetState).
	go func() {
		for range time.Tick(10 * time.Second) {
			a.restoreExpired()
		}
	}()

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           withAuth(authToken, limitBody(a.routes())),
		ReadHeaderTimeout: 10 * time.Second,
	}

	done := make(chan struct{})
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		log.Println("shutting down...")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(ctx) // finish in-flight requests first,
		a.audit.Flush()   // then persist what they logged
		close(done)
	}()

	log.Printf("listening on %s", listenAddr)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		log.Fatal(err)
	}
	<-done
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/state", a.handleGetState)
	mux.HandleFunc("POST /api/state", a.handleSetState)
	mux.HandleFunc("POST /api/group", a.handleSetGroup)
	mux.HandleFunc("POST /api/timer", a.handleTimer)
	mux.HandleFunc("POST /api/pause", a.handlePause)
	mux.HandleFunc("POST /api/resume", a.handleResume)
	mux.HandleFunc("POST /api/preset", a.handleApplyPreset)
	mux.HandleFunc("POST /api/params", a.handleAddParam)
	mux.HandleFunc("DELETE /api/params", a.handleDeleteParam)
	mux.HandleFunc("POST /api/groups", a.handleAddGroup)
	mux.HandleFunc("DELETE /api/groups", a.handleDeleteGroup)
	mux.HandleFunc("GET /api/templates", a.handleGetTemplates)
	mux.HandleFunc("POST /api/templates/import", a.handleImportTemplates)

	mux.HandleFunc("GET /api/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.hb.Info())
	})
	mux.HandleFunc("GET /api/log", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.audit.Recent(50))
	})
	mux.HandleFunc("GET /api/stats", func(w http.ResponseWriter, r *http.Request) {
		daysStr := r.URL.Query().Get("days")
		if daysStr == "" {
			writeJSON(w, a.audit.Stats())
			return
		}
		days, err := strconv.Atoi(daysStr)
		if err != nil {
			days = 7
		}
		writeJSON(w, a.audit.StatsFiltered(min(max(days, 1), 90)))
	})

	mux.HandleFunc("GET /mikrotik/templates.rsc", a.handleTemplatesRsc)
	// Router script download (install + auto-update)
	mux.HandleFunc("/mikrotik/remote-hook.rsc", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.ServeFile(w, r, scriptPath)
	})

	staticFS, _ := fs.Sub(staticFiles, "static")
	mux.Handle("/", http.FileServer(http.FS(staticFS)))
	return mux
}

// restoreExpired reverts params whose timer ran out and audits them.
func (a *app) restoreExpired() {
	for _, name := range a.store.RestoreExpired() {
		a.audit.Log(AuditEntry{Param: name, Action: "expired"})
	}
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// routerSafeToken: the token is pasted into a RouterOS string and an
// http-header-field (comma = header separator), so quotes, $, \ and commas
// would yield a broken script that auto-update would still install.
var routerSafeToken = regexp.MustCompile(`^[A-Za-z0-9._~+=-]*$`)

// deployableScriptVersion returns the script version to offer routers via
// script_update, or "" (never signal an update) when the served script
// would break the router: placeholders not substituted (container started
// without HOST_IP) or a token RouterOS cannot carry.
func deployableScriptVersion(path, token string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		log.Printf("WARN: cannot read script %s: %v", path, err)
		return ""
	}
	if strings.Contains(string(raw), "your-server") {
		log.Printf("WARN: %s still contains the your-server placeholder (HOST_IP unset?) — router auto-update disabled", path)
		return ""
	}
	if !routerSafeToken.MatchString(token) {
		log.Printf("WARN: AUTH_TOKEN contains characters unsafe for RouterOS (allowed: A-Z a-z 0-9 . _ ~ + = -) — router auto-update disabled")
		return ""
	}
	return extractScriptVersion(string(raw))
}

// extractScriptVersion finds `:local scriptVersion "N"` in the script source.
func extractScriptVersion(src string) string {
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, ":local scriptVersion") {
			q1 := strings.Index(line, "\"")
			q2 := strings.LastIndex(line, "\"")
			if q1 != -1 && q2 > q1 {
				return line[q1+1 : q2]
			}
		}
	}
	return ""
}
