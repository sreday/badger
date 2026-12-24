package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sreday/badger/web"
)

// outsideCallers are the changing routes called without the admin password:
// each has its own key, token, or secret link and PIN. They are not held to
// "from Badger's own pages". A new route is either behind the admin sign-in
// or gets a line here.
var outsideCallers = map[string]string{
	// Claude's routines (their own token)
	"POST /snap/api/answers":              "Snap's routine",
	"POST /snap/api/qa":                   "Snap's questions routine",
	"POST /snitch/api/answers":            "Snitch's routine",
	"POST /snoop/api/claude/answers":      "Snoop's routine",
	"POST /snore/api/check":               "Snore's routine",
	"POST /snore/api/answers":             "Snore's routine",
	"POST /snore/api/contacts":            "Snore's routine",
	"POST /snore/api/sources":             "Snore's routine",
	"POST /snore/api/sponsors/answers":    "Snore's routine",
	"POST /snort/api/shots/{job}/edit":    "Snort's headshot routine",
	"POST /snort/api/shots/{job}/verdict": "Snort's headshot routine",
	"POST /snort/api/cutouts/{job}/{n}":   "the cut-out run on GitHub",
	"POST /api/log/{id}":                  "the debugging routine",
	// Reporting, builds, the browser extension
	"POST /snap/api/mail":      "Apps Scripts and builds report a mail (write-only key)",
	"PUT /status/push/{brand}": "the site builds (X-Status-Key)",
	"POST /snoop/ingest":       "the Snoop extension (device token)",
	// Secret links and PINs
	"POST /s/{token}/pin":        "sponsors",
	"POST /s/{token}/sync":       "sponsors' phones",
	"POST /s/{token}/email":      "sponsors",
	"POST /q/{code}/ask":         "the audience",
	"POST /q/{code}/vote":        "the audience",
	"POST /q/{code}/rate":        "the audience",
	"POST /q/{code}/del":         "the audience",
	"POST /q/{code}/pin":         "speakers",
	"POST /q/{code}/mod":         "speakers",
	"POST /q/{code}/logout":      "speakers",
	"POST /sniff/{token}/pin":    "speakers",
	"POST /sniff/{token}/mod":    "speakers",
	"POST /snitch/{token}/{act}": "workers",
	"POST /p/{secret}/live":      "private pages",
}

// changingRoutes reads every route that changes something out of the code, as
// it is mounted on scan.sreday.com.
func changingRoutes(t *testing.T) []string {
	t.Helper()
	re := regexp.MustCompile(`\.Handle(?:Func)?\("(POST|PUT|PATCH|DELETE) ([^"]+)"`)
	var out []string
	for dir, base := range map[string]string{".": "", "../sniff": "", "../snap": "/snap", "../snoop": "/snoop",
		"../snitch": "/snitch", "../snore": "/snore", "../snort": "/snort", "../snug/app": "/snug"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no code (%v)", dir, err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range re.FindAllStringSubmatch(string(src), -1) {
				out = append(out, m[1]+" "+base+m[2])
			}
		}
	}
	return out
}

func TestAdminChangesComeFromOwnPages(t *testing.T) {
	srv, err := newServer(Config{DataDir: t.TempDir(), LumaAPIKey: "test-key", AdminPassword: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.routes()
	param := regexp.MustCompile(`\{[^}]+\}`)
	call := func(route string, prepare func(*http.Request)) *httptest.ResponseRecorder {
		method, path, _ := strings.Cut(route, " ")
		r := httptest.NewRequest(method, "https://scan.example.com"+param.ReplaceAllString(path, "x"), strings.NewReader("{}"))
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Origin", "https://elsewhere.example")
		prepare(r)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	refused := func(rec *httptest.ResponseRecorder) bool {
		return rec.Code == http.StatusForbidden && strings.Contains(rec.Body.String(), web.NotOwnPage)
	}
	routes := changingRoutes(t)
	if len(routes) < 80 {
		t.Fatalf("only %d changing routes found: the reader of routes is broken", len(routes))
	}
	seen := map[string]bool{}
	for _, route := range routes {
		seen[route] = true
		// From another website, with the password the browser adds.
		if !refused(call(route, func(r *http.Request) { r.SetBasicAuth("admin", "pw") })) {
			t.Errorf("%s: another website can press it", route)
		}
		// Without the password: an outside caller reaches its own check,
		// everything else is asked to sign in.
		rec := call(route, func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") })
		if _, outside := outsideCallers[route]; outside {
			if refused(rec) || strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Basic") {
				t.Errorf("%s: an outside caller was stopped (%d)", route, rec.Code)
			}
		} else if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d without the password: put it behind the admin sign-in, or list it in outsideCallers", route, rec.Code)
		}
	}
	for route := range outsideCallers {
		if !seen[route] {
			t.Errorf("%s is listed but gone from the code", route)
		}
	}
	// The same change from Badger's own page goes through.
	r := httptest.NewRequest("POST", "https://scan.example.com/admin/pin/nobody", nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.SetBasicAuth("admin", "pw")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusBadRequest { // no such link: the handler itself answered
		t.Errorf("own page: %d", rec.Code)
	}
}
