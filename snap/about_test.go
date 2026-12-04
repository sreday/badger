package snap

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A company reaching out about sponsoring, hosting or partnering gets one
// sentence on the card: what it does and where its offices are (Marek
// 2026-12-01). It is kept per company and survives a later background check.
func TestCompanyAboutOnCard(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Base: "/snap", DataDir: dir, AdminPassword: "pw", Account: "mark@sreday.com", Every: time.Hour, TZ: "Europe/London"}
	s, err := testNew(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler()
	s.store.Update("t1", func(x *Thread) {
		*x = Thread{ID: "t1", Subject: "Hosting SREday", HistoryID: "5", LastAt: time.Now().Add(-time.Hour), LastFrom: "Jane"}
	})
	answer := func(fields map[string]any) {
		th := map[string]any{"id": "t1", "history": "5", "category": "events", "loose_end": true, "label": "Acme to host", "company": "Acme"}
		for k, v := range fields {
			th[k] = v
		}
		body, _ := json.Marshal(map[string]any{"model": "claude", "threads": []map[string]any{th}})
		if rec := call(t, h, "POST", "/api/answers", "Bearer "+s.token, string(body)); rec.Code != 200 {
			t.Fatalf("answers: %d %s", rec.Code, rec.Body)
		}
	}
	about := "Builds an observability platform for cloud teams; HQ in New York, offices in London and Bangalore."
	answer(map[string]any{"company_about": about})
	page := call(t, h, "GET", "/?view=events&t=t1", "pw", "").Body.String()
	if !strings.Contains(page, `<p class="about">`+about+`</p>`) {
		t.Fatal("the card doesn't say what the company does and where")
	}
	// A later background check without the sentence keeps it.
	answer(map[string]any{"company_facts": "NYC HQ; 400 people."})
	s2, err := testNew(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if f := s2.facts["acme"]; f.About != about || f.Facts != "NYC HQ; 400 people." {
		t.Fatalf("after a check and a restart: %+v", f)
	}
	if !strings.Contains(Instructions, "company_about") {
		t.Fatal("the instructions don't ask for it")
	}
}
