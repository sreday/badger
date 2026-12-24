package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOwnPages(t *testing.T) {
	h := OwnPages(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	const own, other = "https://scan.example.com", "https://elsewhere.example"
	for _, c := range []struct {
		name, method, site, origin, auth string
		want                             int
	}{
		{"own page", "POST", "same-origin", own, "basic", 200},
		{"own form (no-referrer pages send Origin: null)", "POST", "same-origin", "null", "basic", 200},
		{"older browser, own page", "POST", "", own, "basic", 200},
		{"a script with the password", "POST", "", "", "basic", 200},
		{"another website", "POST", "cross-site", other, "basic", 403},
		{"another website, PUT", "PUT", "cross-site", other, "basic", 403},
		{"another subdomain", "POST", "same-site", "https://www.example.com", "basic", 403},
		{"older browser, another website", "POST", "", other, "basic", 403},
		{"older browser, hidden origin", "POST", "", "null", "basic", 403},
		{"a link from another website", "GET", "cross-site", "", "basic", 200},
		{"a token of its own (the extension)", "POST", "cross-site", "chrome-extension://abc", "Bearer t", 200},
		{"no sign-in (the audience)", "POST", "", "null", "", 200},
	} {
		r := httptest.NewRequest(c.method, own+"/x/admin/y", nil)
		if c.site != "" {
			r.Header.Set("Sec-Fetch-Site", c.site)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.auth == "basic" {
			r.SetBasicAuth("admin", "pw")
		} else if c.auth != "" {
			r.Header.Set("Authorization", c.auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != c.want {
			t.Errorf("%s: %d, want %d", c.name, rec.Code, c.want)
		}
	}
}
