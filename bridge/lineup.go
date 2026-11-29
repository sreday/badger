package bridge

// Lineups is what Snort offers Snap: the events whose lineup lives in a
// sheet, and a push of one sheet tab to its website. Snap fixes a cell in
// the sheet itself (snap/fixes.go); the website only ever changes through
// Snort's own push, with Snort's own keys and checks.
type Lineups interface {
	// LineupEvents lists the events Snort can push. Public facts only.
	LineupEvents() []LineupEvent
	// LineupSynced: the website's lineup file is the sheet's tab, byte for
	// byte. An error means it could not be told (no key, feed down, ...).
	LineupSynced(id string) (bool, error)
	// PushLineup pushes the event's tab as it is, like the Push button.
	PushLineup(id, who string) LineupPush
}

// LineupEvent is one event of a site, as its repo describes it.
type LineupEvent struct {
	ID       string // sreday/2026-london-q4, conf42/<short_url>
	Brand    string // sreday llmday platformday conf42
	Name     string // SREday London 2026 Q4, Conf42 DevOps 2027
	Day      string // 2026-12-03
	City     string // in-person only
	Year     int
	Quarter  int
	Tab      string // Conf42 only: the tab's name in the sheet
	Upcoming bool
}

// LineupPush is how a push ended.
type LineupPush struct {
	Result string // pushed, same, refused
	Note   string // Snort's own words, never the sheet's
	URL    string // the commit, when pushed
}
