package snort

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// cfp.ninja emails before it answers, so few go in one call; the ones whose
// email was not sent are not counted as accepted, and the rest still go.
func TestAcceptTalksInSmallCalls(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var q struct{ IDs []uint }
		json.NewDecoder(r.Body).Decode(&q)
		if len(q.IDs) > 10 {
			t.Errorf("%d ids in one call", len(q.IDs))
		}
		a := map[string][]uint{"accepted": q.IDs}
		if calls == 1 {
			a = map[string][]uint{"accepted": q.IDs[1:], "failed": q.IDs[:1]}
		}
		json.NewEncoder(w).Encode(a)
	}))
	defer ts.Close()
	old := acceptURL
	acceptURL = ts.URL
	defer func() { acceptURL = old }()
	t.Setenv("SNORT_ACCEPT_KEY", "test")
	var ids []uint
	for i := uint(1); i <= 23; i++ {
		ids = append(ids, i)
	}
	done, err := acceptTalks("testville2027", ids)
	if err == nil || len(done) != 22 || calls != 3 {
		t.Fatalf("%d done in %d calls, %v", len(done), calls, err)
	}
}
