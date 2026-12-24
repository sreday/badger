package web

import "net/http"

// OwnPages is the one place, for every tool, that stops another website from
// pressing buttons in Badger through a signed-in browser. A browser adds the
// admin password to any request to Badger by itself, whichever page made it;
// it also says which page that was (Sec-Fetch-Site, or Origin in an older
// browser), and a page cannot change that. So a request that changes
// something and carries the admin password must come from Badger's own pages.
//
// Everything else goes straight through: reading, the callers with a key or a
// token of their own (the Claude routines, reporting, the site builds, the
// Snoop extension: a Bearer or X-... header, never the password), and the
// audience's, speakers', sponsors' and workers' pages (a secret link and a
// PIN). A script that uses the password sends neither header and also passes.
func OwnPages(next http.Handler) http.Handler {
	check := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, signedIn := r.BasicAuth(); signedIn && check.Check(r) != nil {
			http.Error(w, NotOwnPage, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// NotOwnPage is what a refused request is told.
const NotOwnPage = "This action has to come from Badger's own page. Open the page and press the button there."
