package snap

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The phone layout lives in the templates' own stylesheets. These checks
// are cheap and catch the regressions that made Snap unusable on a phone:
// a page that no longer fits the screen's width, a field that makes Safari
// zoom, an action that only a mouse can reach.

func phoneTemplate(t *testing.T, name string) string {
	t.Helper()
	data, err := templateFS.ReadFile("templates/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// phoneBlocks returns the bodies of the max-width media queries at or
// under limit px.
func phoneBlocks(css string, limit int) string {
	var out strings.Builder
	re := regexp.MustCompile(`@media \(max-width: (\d+)px\) \{`)
	for _, m := range re.FindAllStringSubmatchIndex(css, -1) {
		px := 0
		for _, c := range css[m[2]:m[3]] {
			px = px*10 + int(c-'0')
		}
		if px > limit {
			continue
		}
		depth, i := 1, m[1]
		for ; i < len(css) && depth > 0; i++ {
			switch css[i] {
			case '{':
				depth++
			case '}':
				depth--
			}
		}
		out.WriteString(css[m[1]:i])
	}
	return out.String()
}

func TestPhonePagesFitTheScreen(t *testing.T) {
	for _, name := range []string{"layout.html", "export.html"} {
		page := phoneTemplate(t, name)
		if !strings.Contains(page, `<meta name="viewport" content="width=device-width, initial-scale=1">`) {
			t.Errorf("%s: no viewport meta, a phone would show the desktop page shrunk", name)
		}
		phone := phoneBlocks(page, 720)
		if phone == "" {
			t.Fatalf("%s: no phone stylesheet", name)
		}
		// Nothing in the phone rules may be given a width a 360px screen cannot hold.
		for _, m := range regexp.MustCompile(`[^-\w](?:min-)?width: (\d+)px`).FindAllStringSubmatch(phone, -1) {
			if len(m[1]) > 3 || (len(m[1]) == 3 && m[1] > "360") {
				t.Errorf("%s: a phone rule sets a width of %spx", name, m[1])
			}
		}
		// Fields at 16px: under that, iOS Safari zooms in on focus.
		if !strings.Contains(phone, "font-size: 16px") {
			t.Errorf("%s: the phone rules no longer set the fields to 16px", name)
		}
	}
}

func TestPhoneCardReachesEverything(t *testing.T) {
	layout := phoneTemplate(t, "layout.html")
	index := phoneTemplate(t, "index.html")
	phone := phoneBlocks(layout, 640)
	for _, want := range []string{
		"body:not(.reading) .detail { display: none; }", // one thing at a time: the list or the card
		".moveseg.low { display: flex;",                 // Move to, with the tabs as taps, under the options
		".pillrow .moveseg, .topicmails:not(.low) { display: none; }",
		"-webkit-line-clamp: 4;",                                            // a long loose end folds, the options come up
		".top.menuopen .midmenus { display: grid; }",                        // the header's menus fold into Menu
		".top .activity { display: flex; grid-column: 1 / -1; grid-row: 2;", // the progress bar keeps its own line under the header
		".top { position: sticky; top: -54px;",                              // and stays pinned to the top of the screen while the rest of the header scrolls away
		".wheel.k3 .o3 { grid-area: o3;",                                    // Other keeps its own row when there are two options
		".wheel .other .mini { width: auto;",                                // the draft pill never covers the words being typed
		".fixsw .switch { flex: none; min-height: 44px;",                    // the outbox switch stays on the screen
		`input[type="password"] { font-size: 16px`,
	} {
		if !strings.Contains(phone, want) {
			t.Errorf("the phone rules lost %q", want)
		}
	}
	// The header's own rule must not reach the forms inside the menus: it
	// pushed the outbox switch off the screen.
	if strings.Contains(layout, ".top .mid form > *") {
		t.Error("the header rule reaches the menus' forms again")
	}
	// Off a phone the tab buttons stay away: the desktop card is unchanged.
	desktop := layout
	for _, block := range strings.SplitAfter(phone, "\n") {
		desktop = strings.Replace(desktop, block, "", 1)
	}
	for _, want := range []string{".moveseg.low, .topicmails.low, .loose .more { display: none; }", ".midmenus { display: contents; }", ".menubtn, .sheetapps { display: none; }"} {
		if !strings.Contains(desktop, want) {
			t.Errorf("off a phone the page lost %q: the phone-only parts would show on the desktop", want)
		}
	}
	for _, want := range []string{`class="pillbtn menubtn`, `<div class="midmenus" id="midmenus">`, `<div class="sheetapps">{{template "apps" "snap"}}</div>`} {
		if !strings.Contains(layout, want) {
			t.Errorf("the header lost %s", want)
		}
	}
	if strings.Contains(phone, "overflow-x: auto") && strings.Contains(phone, ".top .mid { justify-self: stretch;") {
		t.Error("the header is a row to swipe again")
	}
	if !strings.Contains(index, `class="state moveseg low"`) || !strings.Contains(index, `class="tabmove" name="cat"`) || !strings.Contains(index, `formaction="{{$.Base}}/admin/thread/{{$r.ID}}/move"`) {
		t.Error("the card lost its Move to a tab buttons")
	}
	if !strings.Contains(layout, "e.submitter.getAttribute('formaction')") {
		t.Error("the card's buttons no longer honour their own address")
	}
	// Turning on mail that sends itself asks once on a phone.
	if !strings.Contains(layout, "Let Snap send these drafts by itself?") {
		t.Error("the outbox switch lost its question on a phone")
	}
	// No pointer needed: nothing in the phone rules depends on hover.
	if strings.Contains(phone, ":hover") {
		t.Error("a phone rule depends on hover")
	}
}

func TestPhoneListPageReadsInOneColumn(t *testing.T) {
	page := phoneTemplate(t, "export.html")
	phone := phoneBlocks(page, 720)
	for _, want := range []string{
		".cols { grid-template-columns: 1fr; }",
		".col ul { max-height: none; overflow: visible; }", // no box that scrolls inside the page
		"overflow-wrap: anywhere",                          // a long title or company wraps, never widens the page
	} {
		if !strings.Contains(phone, want) {
			t.Errorf("the list page's phone rules lost %q", want)
		}
	}
	for _, want := range []string{`id="titles"`, `id="companies"`, `href="#titles"`, `href="#companies"`, `data-rows="{{.Rows}}"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the list page lost %s", want)
		}
	}
}

// "All threads" floats beside a positioned row; without its own layer that
// row lies over it and the tap never reaches the button.
func TestAllThreadsIsAboveTheRowBesideIt(t *testing.T) {
	b, err := os.ReadFile("templates/layout.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), ".backbtn { float: left; position: relative; z-index: 2;") {
		t.Fatal("on a phone the All threads button must sit above the row beside it, or it cannot be tapped")
	}
}
