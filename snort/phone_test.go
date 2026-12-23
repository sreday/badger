package snort

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Snort is used from a phone (Marek approves speakers there). No browser
// runs in the tests; these are the cheap things whose loss would break the
// phone pages without anybody at a desk noticing.

func phonePage(t *testing.T, s *Server, path string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.SetBasicAuth("u", "p")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d", path, rec.Code)
	}
	return rec.Body.String()
}

var (
	phoneBlock = regexp.MustCompile(`@media \(max-width: 700px\) \{`)
	fileInput  = regexp.MustCompile(`<input type="file"[^>]*>`)
	fixedWidth = regexp.MustCompile(`[^-\w]width:\s*(\d+)px`)
)

func TestPagesAreBuiltForAPhone(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), AdminUser: "u", AdminPassword: "p"})
	if err != nil {
		t.Fatal(err)
	}
	for path, own := range map[string][]string{
		"/":             {`.log tr { display: grid;`, `.seg.brands { display: flex; width: 100%; }`},
		"/certificates": {`.seg.brands { display: flex; width: 100%; }`, `id="keys"`, `.who form, .keyrow form { flex: 1 1 100%; }`},
		"/speakers":     {`id="viewer"`, `id="vuse"`, `id="redolist"`, `.needs .pics { display: flex;`, `class="phoneonly"`},
	} {
		page := phonePage(t, s, path)
		if !strings.Contains(page, `<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">`) {
			t.Errorf("%s: the viewport line is gone: a phone would show the desktop page, shrunk", path)
		}
		// The shared phone rules (layout.html) and the page's own.
		if n := len(phoneBlock.FindAllString(page, -1)); n < 2 {
			t.Errorf("%s: %d phone style blocks, want the layout's and the page's own", path, n)
		}
		for _, want := range append(own, `.seg.big { grid-column: auto;`, `safe-area-inset-bottom`, `input[type=text], input[type=url], textarea, select { font-size: 16px;`) {
			if !strings.Contains(page, want) {
				t.Errorf("%s: the phone page lost %q", path, want)
			}
		}
		// Nothing has a fixed width a 360 px phone cannot hold.
		for _, m := range fixedWidth.FindAllStringSubmatch(page, -1) {
			if px, _ := strconv.Atoi(m[1]); px > 360 {
				t.Errorf("%s: a fixed width of %d px does not fit a phone", path, px)
			}
		}
		// A photo is picked from the phone's library: "capture" would open the
		// camera only, and anything but an image type hides the library.
		for _, in := range fileInput.FindAllString(page, -1) {
			if strings.Contains(in, "capture") || !strings.Contains(in, `accept="image/`) {
				t.Errorf("%s: this file field does not offer the photo library: %s", path, in)
			}
		}
	}
	// The photo fields the Speakers page writes itself (Redo a headshot).
	sp := phonePage(t, s, "/speakers")
	if n := strings.Count(sp, `accept="image/*"`); n < 3 {
		t.Errorf("/speakers: %d photo fields take any image, want the card's and the two Redo ones", n)
	}
}

// Finished headshots are added from a computer: a phone does not show the panel.
func TestAddHeadshotsIsNotOnAPhone(t *testing.T) {
	b, err := os.ReadFile("templates/speakers.html")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `id="addshots"`) || !strings.Contains(s, "#addshots { display: none; }") {
		t.Fatal("the Add headshots panel must be hidden on a phone")
	}
}

// The finished headshot opens large on every screen, by click or by keyboard,
// so the viewer's styles are not inside the phone's media query.
func TestReadyHeadshotEnlarges(t *testing.T) {
	b, err := os.ReadFile("templates/speakers.html")
	if err != nil {
		t.Fatal(err)
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	for _, want := range []string{`aria-label="Enlarge the headshot of `, "cursor: zoom-in", "e.target.closest('.needs.ready figure img')",
		"e.target.matches('.needs.ready figure img')", "\n    .viewer { position: fixed;"} {
		if !strings.Contains(s, want) {
			t.Errorf("speakers page lacks %q", want)
		}
	}
}
