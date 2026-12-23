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
	PushLineup(id string) LineupPush
	// ProposeCoSpeaker puts a card on Snort's Speakers tab: a second speaker
	// somebody asked to add to a talk that is on the lineup. Nothing changes
	// until the card is clicked there. The same Key is the same card: its id
	// comes back however often it is proposed.
	ProposeCoSpeaker(c CoSpeaker) (id string, err error)
	// ProposeTalk puts a card on Snort's Speakers tab: a new title (and
	// abstract) somebody asked for, for a talk that is on the lineup. Nothing
	// changes until the card is clicked there. The same Key is the same card.
	ProposeTalk(c TalkChange) (id string, err error)
	// ProposeMove puts a card on Snort's Speakers tab: a talk on Snort's
	// waitlist, for another event its speaker asked to move to. Nothing
	// changes until the card is clicked there. The same Key is the same card.
	ProposeMove(c TalkMove) (id string, err error)
	// ProposalState: waiting, working, needs, done, skipped; "" = no such card.
	ProposalState(id string) string
}

// TalkChange is a new title and abstract for a talk, as the mail gave them.
type TalkChange struct {
	Key      string // the asker's side's own key for this ask
	EventID  string
	Speaker  string // a speaker of the talk, as the lineup names them
	Thread   string // the mail thread, for the card's Gmail link
	Title    string
	Abstract string // "" = the abstract stays
}

// TalkMove is a waitlisted speaker's wish to speak at another event.
type TalkMove struct {
	Key     string // the asker's side's own key for this ask
	EventID string // the event they would like to move to
	Speaker string // as the waitlist email named them
	Thread  string // the mail thread, for the card's Gmail link
	Asker   string // the address that asked: it must be the speaker's own
	Team    bool   // the asker is on the organisers' team
}

// CoSpeaker is a second speaker to add to a talk, as the mail gave it.
type CoSpeaker struct {
	Key      string // the asker's side's own key for this ask
	EventID  string
	Speaker  string // who is on the lineup now, as the lineup names them
	Thread   string // the mail thread, for the card's Gmail link
	Name     string
	LinkedIn string
	Email    string // for the onboarding email; it goes to the sheet's email column only
	Company  string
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
