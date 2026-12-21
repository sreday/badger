// Package ff kept the Filmforum practice app's addresses on scan.sreday.com
// while its tools were being built. The app has since moved to Filmforum's own
// domain, and Moved sends the old addresses there.
//
// Handler is the earlier pass-through, kept for going back: where the app runs
// is set on the server only (FF_UPSTREAM), never in this repo.
package ff

import (
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
)

// Handler forwards requests (with the /ff prefix already removed) to upstream.
func Handler(upstream string) http.Handler {
	u, err := url.Parse(strings.TrimRight(upstream, "/"))
	if upstream == "" || err != nil || u.Scheme == "" || u.Host == "" {
		return http.NotFoundHandler()
	}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(u)
			r.Out.Host = u.Host
			r.Out.Header.Del("Cookie")
			r.Out.Header.Del("Authorization")
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
			resp.Header.Set("Referrer-Policy", "no-referrer")
			// A redirect from the app points at its own address: keep people on ours.
			if loc := resp.Header.Get("Location"); strings.HasPrefix(loc, "/") {
				resp.Header.Set("Location", "/ff"+loc)
			} else if strings.HasPrefix(loc, u.String()) {
				resp.Header.Set("Location", "/ff"+strings.TrimPrefix(loc, u.String()))
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "The Filmforum app is not answering right now. Try again in a minute.", http.StatusBadGateway)
		},
	}
	return proxy
}

// Moved sends the old addresses under /ff/ (prefix already removed) to the
// app's new home, dest, where the same key or personal code is carried in the
// address instead of the path. It knows no secret: whatever sat in the folder's
// place is passed on, and the new home decides whether it opens anything.
// Only pages people open are forwarded; the old app's own calls are not.
func Moved(dest string) http.Handler {
	dest = strings.TrimRight(dest, "/")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		key, rest := parts[0], strings.Join(parts[1:], "/")
		if key == "" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			http.NotFound(w, r)
			return
		}
		q := url.Values{}
		page := ""
		switch {
		case rest == "karta" && r.URL.Query().Get("k") != "":
			page = "/karta/"
			q.Set("k", r.URL.Query().Get("k"))
		case rest == "", rest == "karta", rest == "testowanie", rest == "testowanie/en":
			page = "/" + rest
			if rest != "" {
				page += "/"
			}
			q.Set("t", key)
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, dest+page+"?"+q.Encode(), http.StatusFound)
	})
}
