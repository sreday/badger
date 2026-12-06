// Package sites reads the conference websites' GitHub repos (sreday,
// llmday, platformday, PEC): each event's folder and metadata.yml, its
// sponsors, partners and talks.csv.
package sites

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The conference websites list each event's sponsors in
// <event folder>/metadata.yml, next to the event's Luma id:
//
//	luma_evt: evt-qQfoSkUnT6B5o11
//	sponsors:
//	  - logo: harness.png
//	    url: https://harness.io/
//	    name: Harness          # optional; otherwise taken from the logo
//
// Snout reads those files from GitHub so every paying sponsor gets a sponsor
// link without typing. Partners (meetups, media, sister conferences) are left
// out the same way the websites split them: by listing the logo in the
// repo's partners.yaml.

var defaultSiteRepos = []string{
	"sreday/sreday",
	"sreday/llmday",
	"sreday/platformday",
	"Prompt-Engineering-Conference/2026.promptengineering.rocks",
}

var (
	APIURL = "https://api.github.com"
	RawURL = "https://raw.githubusercontent.com"
)

// Sponsor is one sponsor listed on an event page.
type Sponsor struct {
	Name string
	URL  string
	Logo string
}

// partnerKeys are the partners.yaml lists of logos that are not paying
// sponsors; hidden_duplicates are extra logo variants, also skipped.
var partnerKeys = map[string]bool{
	"non_sponsor_orgs":              true,
	"community_partners":            true,
	"sister_conferences_job_boards": true,
	"minor_companies":               true,
	"hidden_duplicates":             true,
}

// parsePartners returns the lowercased logo file names listed as partners.
func parsePartners(yml string) map[string]bool {
	out := make(map[string]bool)
	in := false
	for _, line := range strings.Split(yml, "\n") {
		line = strings.TrimRight(StripComment(line), " \t\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' && line[0] != '-' {
			key, _, _ := strings.Cut(line, ":")
			in = partnerKeys[strings.TrimSpace(key)]
			continue
		}
		if item, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok && in {
			out[strings.ToLower(Unquote(item))] = true
		}
	}
	return out
}

var eventDirRe = regexp.MustCompile(`^20\d\d-`)

// ListSponsors returns event id -> sponsors listed on its pages, across
// all repos. A sponsor listed on two sites for one event (LLMday + PEC
// London) appears once.
func ListSponsors(repos []string) (map[string][]Sponsor, error) {
	type page struct {
		eventID  string
		sponsors []Sponsor
	}
	var (
		mu    sync.Mutex
		pages []page
		errs  []string
		wg    sync.WaitGroup
	)
	// The partner lists are kept in sync across the sites, but LLMday +
	// PEC London is on two of them, so use every repo's list everywhere.
	partners := make(map[string]bool)
	for _, repo := range repos {
		body, err := Get(RawURL + "/" + repo + "/HEAD/partners.yaml")
		if err != nil {
			if strings.Contains(err.Error(), "HTTP 404") {
				continue // a site without partners
			}
			// Without the list, partners would get links: add nothing.
			return nil, fmt.Errorf("%s partners.yaml: %w", repo, err)
		}
		for logo := range parsePartners(string(body)) {
			partners[logo] = true
		}
	}

	for _, repo := range repos {
		dirs, err := listEventDirs(repo)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", repo, err))
			continue
		}
		for _, dir := range dirs {
			wg.Add(1)
			go func(repo, dir string) {
				defer wg.Done()
				body, err := Get(RawURL + "/" + repo + "/HEAD/" + dir + "/metadata.yml")
				if err != nil {
					mu.Lock()
					errs = append(errs, fmt.Sprintf("%s/%s: %v", repo, dir, err))
					mu.Unlock()
					return
				}
				id, sponsors := ParseMetadata(string(body))
				if id == "" {
					return
				}
				mu.Lock()
				pages = append(pages, page{id, sponsors})
				mu.Unlock()
			}(repo, dir)
		}
	}
	wg.Wait()

	out := make(map[string][]Sponsor)
	for _, p := range pages {
	next:
		for _, sp := range p.sponsors {
			if partners[strings.ToLower(path.Base(sp.Logo))] {
				continue
			}
			for _, have := range out[p.eventID] {
				if strings.EqualFold(have.Name, sp.Name) {
					continue next
				}
			}
			out[p.eventID] = append(out[p.eventID], sp)
		}
	}
	if len(errs) > 0 {
		return out, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return out, nil
}

// listEventDirs returns the repo's top-level event folders (2026-amsterdam-q4).
// Finished events live under past/ and are skipped.
func listEventDirs(repo string) ([]string, error) {
	body, err := Get(APIURL + "/repos/" + repo + "/contents/")
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if e.Type == "dir" && eventDirRe.MatchString(e.Name) {
			dirs = append(dirs, e.Name)
		}
	}
	return dirs, nil
}

// Get fetches a file from GitHub (or the sites), at most 1 MB.
func Get(url string) ([]byte, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	// GitHub's API allows 60 anonymous requests an hour per address, shared
	// by everything on the server; logged in it is 5,000. Any of Snort's
	// site keys can read public repos.
	if strings.HasPrefix(url, APIURL) {
		if tok := readToken(); tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

// ParseMetadata pulls luma_evt and the sponsors list out of metadata.yml.
// It reads only those two keys, so the rest of the file can be anything.
func ParseMetadata(yml string) (eventID string, sponsors []Sponsor) {
	inSponsors := false
	var cur map[string]string
	flush := func() {
		if cur == nil {
			return
		}
		name := cur["name"]
		if name == "" {
			name = nameFromLogo(cur["logo"])
		}
		if name != "" {
			sponsors = append(sponsors, Sponsor{Name: name, URL: cur["url"], Logo: cur["logo"]})
		}
		cur = nil
	}
	for _, line := range strings.Split(yml, "\n") {
		line = strings.TrimRight(StripComment(line), " \t\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' && line[0] != '-' {
			flush()
			key, val, _ := strings.Cut(line, ":")
			inSponsors = key == "sponsors"
			if key == "luma_evt" {
				eventID = Unquote(val)
			}
			continue
		}
		if !inSponsors {
			continue
		}
		item := strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(item, "- "); ok {
			flush()
			cur = map[string]string{}
			item = rest
		}
		if cur == nil {
			continue
		}
		if key, val, ok := strings.Cut(item, ":"); ok {
			cur[strings.TrimSpace(key)] = Unquote(val)
		}
	}
	flush()
	return eventID, sponsors
}

// StripComment drops a YAML comment from a line.
func StripComment(line string) string {
	// "# " only counts as a comment at the start or after a space, so URLs
	// with fragments survive.
	if i := strings.Index(line, " #"); i >= 0 {
		return line[:i]
	}
	if strings.HasPrefix(strings.TrimSpace(line), "#") {
		return ""
	}
	return line
}

// Unquote trims a YAML value and its quotes.
func Unquote(v string) string {
	return strings.Trim(strings.TrimSpace(v), `"'`)
}

// nameFromLogo turns "jug-amsterdam.png" into "JUG Amsterdam". Short words
// are usually acronyms (ING, GDG, PEC); a name: field overrides this.
func nameFromLogo(logo string) string {
	stem := strings.TrimSuffix(path.Base(logo), path.Ext(logo))
	var words []string
	for _, w := range strings.FieldsFunc(stem, func(r rune) bool { return r == '-' || r == '_' || r == '.' }) {
		switch strings.ToLower(w) {
		case "full", "black", "white", "dark", "light", "logo":
			// logo variants, not part of the name
		default:
			words = append(words, w)
		}
	}
	for i, w := range words {
		if len(w) <= 3 {
			words[i] = strings.ToUpper(w)
		} else {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// Repos returns SITE_REPOS (comma-separated owner/repo) or the defaults.
func Repos() []string {
	if v := os.Getenv("SITE_REPOS"); v != "" {
		var repos []string
		for _, r := range strings.Split(v, ",") {
			if r = strings.TrimSpace(r); r != "" {
				repos = append(repos, r)
			}
		}
		return repos
	}
	return defaultSiteRepos
}

// TokenFor: the GitHub key Snort keeps for one owner (SNORT_GITHUB_TOKENS
// "owner=token,..."), else SITES_GITHUB_TOKEN; "" when there is none.
func TokenFor(owner string) string {
	for _, kv := range strings.Split(os.Getenv("SNORT_GITHUB_TOKENS"), ",") {
		if o, t, ok := strings.Cut(kv, "="); ok && strings.EqualFold(strings.TrimSpace(o), owner) && strings.TrimSpace(t) != "" {
			return strings.TrimSpace(t)
		}
	}
	return strings.TrimSpace(os.Getenv("SITES_GITHUB_TOKEN"))
}

// readToken: a GitHub key for reading, from SITES_GITHUB_TOKEN or the first
// of Snort's site keys (SNORT_GITHUB_TOKENS="owner=token,...").
func readToken() string {
	if t := strings.TrimSpace(os.Getenv("SITES_GITHUB_TOKEN")); t != "" {
		return t
	}
	for _, kv := range strings.Split(os.Getenv("SNORT_GITHUB_TOKENS"), ",") {
		if _, t, ok := strings.Cut(kv, "="); ok && strings.TrimSpace(t) != "" {
			return strings.TrimSpace(t)
		}
	}
	return ""
}
