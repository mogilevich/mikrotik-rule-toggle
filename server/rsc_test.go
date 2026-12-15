package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Invariants of the router script that, when broken, silently kill the
// sync loop on the router (and auto-update would ship the breakage).
func TestRouterScriptInvariants(t *testing.T) {
	raw, err := os.ReadFile("../mikrotik/remote-hook.rsc")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)

	lines := strings.Split(strings.TrimRight(src, "\n"), "\n")
	if last := lines[len(lines)-1]; last != "# remote-hook EOF" {
		t.Errorf("last line must be the EOF marker (auto-update truncation guard), got %q", last)
	}
	if v := extractScriptVersion(src); v == "" {
		t.Error("scriptVersion not found")
	}

	// http-header-field: comma is the header separator (v21/v22 brick).
	// Every comma-separated part of a literal must be a "Name: value" header.
	header := regexp.MustCompile(`^[A-Za-z][A-Za-z-]*: `)
	fields := regexp.MustCompile(`http-header-field="([^"]*)"`).FindAllStringSubmatch(src, -1)
	if len(fields) == 0 {
		t.Fatal("no http-header-field found")
	}
	for _, f := range fields {
		for _, part := range strings.Split(f[1], ",") {
			if !header.MatchString(part) {
				t.Errorf("http-header-field %q: part %q is not a header (stray comma?)", f[1], part)
			}
		}
	}
	// Header fragments appended to http-header-field must start with ",Name: "
	for _, m := range regexp.MustCompile(`:set (seenHdr|kidHdr|clockHdr) "([^"]*)"`).FindAllStringSubmatch(src, -1) {
		if !strings.HasPrefix(m[2], ",X-") || strings.Count(m[2], ",") != 1 {
			t.Errorf("%s fragment %q must be exactly one \",X-...\" header", m[1], m[2])
		}
	}
	// The literal placeholder may appear only where entrypoint.sh substitutes it
	for i, l := range lines {
		if strings.Contains(l, "your-server") && !strings.Contains(l, "http://your-server:8080/") {
			t.Errorf("line %d: unexpected your-server literal (entrypoint sed would rewrite it): %s", i+1, l)
		}
	}
}
