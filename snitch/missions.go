package snitch

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Mission is one kind of work from the catalogue. From/To are days around
// the event (negative = before the first day; positive = after the last).
type Mission struct {
	ID      string
	Name    string
	Set     string // inperson | conf42 | generic | custom
	Tab     string // custom missions: the tab they were added to (generic or a brand)
	Brand   string // generic missions tied to a brand's page (colour only)
	From    int
	To      int
	Monday  bool   // "This week" post: the Monday of the event's week
	Repeat  string // "" = once per event, daily, weekly
	Minutes int
	How     string
	Links   []string
	// Reach: the task has a best hour. Minutes from midnight in the
	// audience's own time (the event's city; New York for Conf42 and
	// generic): mid-morning, when people read and answer.
	Reach int
	// Short is the gist for the pill and the shelf ("LinkedIn follow
	// invites"); Name stays the whole sentence, for the worker's page.
	Short string
	// Parked: kept, but not offered on the board or to the planner
	// (Community Heroes, since December 25 2026).
	Parked bool
	// Where the work happens (Company LinkedIn, Luma, Email): the note
	// tab's default, editable per mission on the board.
	Where string
	// Per30: how many (Unit) fit in half an hour; the quantity follows the
	// mission's length. Max is a hard limit (LinkedIn's invites a month).
	Per30 float64
	Unit  string
	Max   int
	// Link: a task with no event that still has a page to work from.
	Link string
	// Added: when a task was added by hand (the weekly review tidies the
	// names of the week's new ones).
	Added time.Time `json:",omitzero"`
}

// Best hours, on the audience's own clock (common sense, Marek
// 2026-11-29: "allow Claude to pick the best time for each task"):
// mail and messages mid-morning, when an inbox is read and answered;
// LinkedIn posts at the start of the working day, when the feed is busiest.
const (
	reachMorning = 10 * 60
	reachPost    = 9 * 60
	reachEarly   = 8 * 60 // mail that should be the first thing read on a Monday
)

const (
	howGeneral  = "Friendly, energetic, community tone, not corporate. Open with a short question about real incident or on-call life, invite readers to see themselves, list the roles inline with emojis, then the event name and city, date, venue, focus areas, a short call to action and the registration link. Add a video or a catchy meme. Tag the speakers."
	howCarousel = "Use the Canva template with the speakers' headshots. Tag ALL speakers and their companies. Export as PDF from Canva and upload it as a document on LinkedIn. Be creative, don't sound like ChatGPT."
	howSpeaker  = "One post + headshot per speaker, 5-7 posts a day up to the day of the conference. One catchy line (a question, a blunt observation or a short quote, different every time), the talk title written plainly, what the speaker will share, date and time, the link, a short bio line. Tag the speaker and the company."
	howFollow   = "Invite people to follow the page, from the company account and from each private LinkedIn account."
)

// catalogue: the in-person set comes from the team's social media deck,
// the Conf42 set from conf42_crm_actions.csv, the rest from the event
// playbook. Only work a remote assistant does.
var catalogue = []Mission{
	// In-person events: SREday, LLMday, PLATFORMday, PEC.
	{ID: "ip-outreach", Short: "Speaker outreach", Where: "LinkedIn / email", Per30: 10, Unit: "speakers", Reach: reachMorning, Name: "Speaker outreach for gaps", Set: "inperson", From: -70, To: -28, Repeat: "daily", Links: []string{"cfp", "fasttrack"},
		How: "Find and invite speakers for the open slots. Invited speakers submit through the fast track page; everyone else through the CFP."},
	{ID: "ip-li-event", Reach: reachPost, Short: "LinkedIn event", Where: "Company LinkedIn", Name: "Create the LinkedIn event, publish as a post", Set: "inperson", From: -60, To: -30, Links: []string{"event", "mediakit"},
		How: "Create the event on the conference's LinkedIn page, then publish it as a post."},
	{ID: "ip-general", Reach: reachPost, Short: "Announcement post", Where: "Company LinkedIn", Name: "General post announcing the conference", Set: "inperson", From: -35, To: -25, Links: []string{"event", "mediakit"}, How: howGeneral},
	{ID: "ip-carousel", Reach: reachPost, Short: "Speaker carousel", Where: "Company LinkedIn", Name: "Carousel tagging speakers", Set: "inperson", From: -35, To: -25, Links: []string{"carousel", "event"}, How: howCarousel},
	{ID: "ip-onboard", Reach: reachMorning, Short: "Onboard speakers", Where: "Email", Name: "Onboard speakers", Set: "inperson", From: -28, To: -14, Links: []string{"onboarding", "event"},
		How: "Send every confirmed speaker the onboarding email and chase the ones who haven't answered."},
	{ID: "ip-teasers", Reach: reachEarly, Short: "Speaker promo emails", Where: "Email", Name: "Share teasers with speakers", Set: "inperson", From: -21, To: -14, Links: []string{"teasers"},
		How: "Send each speaker their card from the teasers page with a ready-to-post text, and ask them to post it. Schedule it for a Monday morning in the event's city, about three weeks before."},
	{ID: "ip-speaker-posts", Reach: reachPost, Short: "Speaker posts", Where: "Company LinkedIn", Per30: 3, Unit: "posts", Name: "Separate post for each speaker", Set: "inperson", From: -28, To: 0, Repeat: "daily", Links: []string{"thumbs", "event"}, How: howSpeaker},
	{ID: "ip-heroes", Parked: true, Short: "Chase Heroes", Where: "Email", Reach: reachMorning, Name: "Chase sleeping Community Heroes", Set: "inperson", From: -28, To: 0, Repeat: "weekly", Links: []string{"status", "communityhero"},
		How: "On the status page's Heroes tab: anyone with no form a day after their Luma email needs a nudge."},
	{ID: "ip-next-week", Reach: reachPost, Short: "\"Next week\" post", Where: "Company LinkedIn", Name: "\"Next week\" post", Set: "inperson", From: -9, To: -5, Links: []string{"event"}, How: "A short LinkedIn post: the conference is next week."},
	{ID: "ip-this-week", Reach: reachPost, Short: "\"This week\" post", Where: "Company LinkedIn", Name: "\"This week\" post", Set: "inperson", Monday: true, Links: []string{"event"}, How: "A short LinkedIn post on the Monday of the conference week."},
	{ID: "ip-tomorrow", Reach: reachPost, Short: "\"Tomorrow\" post", Where: "Company LinkedIn", Name: "\"Tomorrow\" post", Set: "inperson", From: -1, To: -1, Links: []string{"event"}, How: "A short LinkedIn post the day before the conference."},
	{ID: "ip-approve-heroes", Parked: true, Short: "Approve Heroes", Where: "Luma", Name: "Approve Community Heroes on Luma", Set: "inperson", From: 1, To: 3, Links: []string{"luma", "status"}},
	{ID: "ip-decks", Short: "Chase slide decks", Where: "Email", Reach: reachMorning, Name: "Chase missing slide decks", Set: "inperson", From: 1, To: 7, Links: []string{"deckdump", "event"},
		How: "Ask the speakers whose slides are still missing to upload them on the deck dump page."},

	// From the team's weekly lists (May to December 2026): the work that
	// was given every week and had no task of its own yet.
	{ID: "ip-attendees", Short: "Attendee outreach", Where: "Personal LinkedIn", Per30: 10, Unit: "people", Reach: reachMorning, Name: "Invite local people to attend, with the event's code", Set: "inperson", From: -60, To: -1, Repeat: "daily", Links: []string{"event"},
		How: "Message people near the event's city who would want to be there (engineering leaders, senior SRE and platform people, active lately): the short invitation with this week's code. First-degree connections first."},
	{ID: "ip-li-invites", Short: "LinkedIn event invites", Where: "LinkedIn event", Per30: 100, Unit: "invites", Name: "Invite connections to the LinkedIn event", Set: "inperson", From: -45, To: -1, Repeat: "weekly", Links: []string{"event"},
		How: "Open the LinkedIn event as an admin and invite connections, from the company page and from each account you manage, as far as LinkedIn allows."},
	{ID: "ip-cards", Short: "Speaker cards", Where: "Canva", Name: "Make the speaker cards (plain and city view)", Set: "inperson", From: -60, To: -14, Repeat: "weekly", Links: []string{"teasers"},
		How: "A card per new speaker from the city's Canva template: the plain one for LinkedIn, the city view for emails."},
	{ID: "ip-luma-speakers", Short: "Speakers on Luma", Where: "Luma", Name: "Register the confirmed speakers on Luma", Set: "inperson", From: -28, To: -7, Links: []string{"luma"},
		How: "Add every confirmed speaker to the event on Luma. Check each email twice."},
	{ID: "ip-ambassadors", Short: "Ambassador emails", Where: "Email", Reach: reachMorning, Name: "Email the ambassadors a card, a ready post and their code", Set: "inperson", From: -30, To: -14, Links: []string{"ambassadors", "teasers"},
		How: "A scheduled email to each ambassador: the promo card, a suggested post and the ambassador code."},
	{ID: "ip-live", Short: "Live posting", Where: "Company LinkedIn", Name: "Post the talks live during the event", Set: "inperson", From: 0, To: 0, Repeat: "daily", Links: []string{"event"},
		How: "Post each talk as it happens, from the photos the team sends: tag the speaker and the company. No other scheduled posts on that day."},
	{ID: "ip-certs", Short: "Certificates", Where: "Email", Reach: reachMorning, Name: "Check the certificates run in Snort", Set: "inperson", From: 1, To: 7, Links: []string{"event"}},
	{ID: "ip-photos", Short: "Event photos post", Where: "Company LinkedIn", Reach: reachPost, Name: "Post about the event with its photos", Set: "inperson", From: 1, To: 10, Links: []string{"event"},
		How: "A thank-you post with the best photos: tag the speakers, the sponsors and the host."},
	// Materials the websites already build that no task used yet.
	{ID: "ip-venue-post", Short: "Venue post", Where: "Company LinkedIn", Reach: reachPost, Name: "Post about the venue", Set: "inperson", From: -21, To: -10, Links: []string{"venue", "event"},
		How: "Where it is, how to get there, what the room looks like: tag the host."},
	{ID: "ip-schedule-post", Short: "Schedule post", Where: "Company LinkedIn", Reach: reachPost, Name: "Post the schedule once it is out", Set: "inperson", From: -14, To: -7, Links: []string{"event"}},
	{ID: "ip-sponsors-post", Short: "Sponsors post", Where: "Company LinkedIn", Reach: reachPost, Name: "Thank the sponsors in a post", Set: "inperson", From: -14, To: -3, Links: []string{"event", "mediakit"},
		How: "One post thanking the event's sponsors: tag each company."},
	{ID: "ip-ambassadors-post", Short: "Ambassadors post", Where: "Company LinkedIn", Reach: reachPost, Name: "Thank the ambassadors in a post", Set: "inperson", From: -40, To: -20, Links: []string{"ambassadors"},
		How: "A post with the ambassadors' portraits from the ambassadors page: tag them."},
	{ID: "ip-recordings", Short: "Recordings posts", Where: "Company LinkedIn", Reach: reachPost, Name: "Post the talk recordings as they come out", Set: "inperson", From: 7, To: 30, Repeat: "weekly", Links: []string{"event"},
		How: "One post per recording: the talk, the speaker tagged, the link to watch."},

	// Conf42 (online): its own set, never mixed with the in-person one.
	{ID: "c42-outreach", Short: "Speaker outreach", Where: "LinkedIn / email", Per30: 10, Unit: "speakers", Reach: reachMorning, Name: "Outreach to additional speakers for gaps", Set: "conf42", From: -45, To: -35, Repeat: "daily", Links: []string{"cfp"}},
	{ID: "c42-review", Short: "Review CFP", Where: "cfp.ninja", Name: "Export and review submissions from cfp.ninja", Set: "conf42", From: -33, To: -27, Links: []string{"cfp"}},
	{ID: "c42-publish", Short: "Publish conference", Name: "Publish conference", Set: "conf42", From: -27, To: -23, Links: []string{"event"}},
	{ID: "c42-onboard", Reach: reachMorning, Short: "Onboard speakers", Where: "Email", Name: "Onboard selected speakers", Set: "conf42", From: -27, To: -21, Links: []string{"event", "record"}},
	{ID: "c42-teasers", Reach: reachEarly, Short: "Speaker promo emails", Where: "Email", Name: "Share teasers with speakers", Set: "conf42", From: -23, To: -19, Links: []string{"teasers"},
		How: "Send each speaker their card from the teasers page with a ready-to-post text, and ask them to post it. Schedule it for a Monday morning, about three weeks before."},
	{ID: "c42-posts", Reach: reachPost, Short: "Speaker posts", Where: "Company LinkedIn", Per30: 3, Unit: "posts", Name: "Publish speaker announcements and conference posts", Set: "conf42", From: -21, To: -10, Repeat: "daily", Links: []string{"thumbs", "carousel", "event"}, How: howSpeaker},
	{ID: "c42-factory", Short: "Video factory", Name: "Activate the factory, review uploaded videos", Set: "conf42", From: -7, To: -3, Repeat: "daily", Links: []string{"factory", "record"}},
	{ID: "c42-certs", Short: "Speaker certificates", Where: "Email", Name: "Check the certificates run in Snort", Set: "conf42", From: 5, To: 7, Links: []string{"event"}},

	{ID: "c42-attendees", Short: "Attendee outreach", Where: "Personal LinkedIn", Per30: 10, Unit: "people", Reach: reachMorning, Name: "Invite the right people to register", Set: "conf42", From: -30, To: -1, Repeat: "daily", Links: []string{"event"},
		How: "Message people the topic is made for (see the event's audience notes) with the short invitation and the link."},
	{ID: "c42-li-event", Short: "LinkedIn event", Where: "Company LinkedIn", Name: "Create the LinkedIn event", Set: "conf42", From: -30, To: -14, Links: []string{"event"},
		How: "Create the event on the Conf42 page, with the website's banner."},
	{ID: "c42-li-invites", Short: "LinkedIn event invites", Where: "LinkedIn event", Per30: 100, Unit: "invites", Name: "Invite connections to the LinkedIn event", Set: "conf42", From: -21, To: -1, Repeat: "weekly", Links: []string{"event"}},
	{ID: "c42-meetup", Short: "Meetup event", Where: "Meetup", Name: "Create the event on Meetup and invite people", Set: "conf42", From: -21, To: -7, Links: []string{"event"}},
	{ID: "c42-week-post", Short: "\"This week\" post", Where: "Company LinkedIn", Reach: reachPost, Name: "Post about this week's event, tagging the speakers", Set: "conf42", Monday: true, Links: []string{"event", "teasers"}},
	// Materials the site already builds that no task used yet.
	{ID: "c42-blog", Short: "Blog post share", Where: "Company LinkedIn", Reach: reachPost, Name: "Share the event's blog post", Set: "conf42", From: -14, To: -7, Links: []string{"blog", "event"}},
	{ID: "c42-talk-posts", Short: "Talk posts", Where: "Company LinkedIn", Reach: reachPost, Name: "Post the talks after the event: video, slides, transcript", Set: "conf42", From: 3, To: 21, Repeat: "weekly", Links: []string{"event"},
		How: "One post per talk: what it is about, the speaker tagged, the link to the talk page."},

	// Luma: the same for every event, in-person and Conf42.
	{ID: "lu-guests", Short: "Luma guests", Where: "Luma", Name: "Luma: approve guests, answer questions", Set: "all", From: -30, To: 0, Repeat: "daily", Links: []string{"luma"},
		How: "Approve or decline pending guests and answer their questions."},
	{ID: "lu-invite", Reach: reachMorning, Short: "Luma invites", Where: "Luma", Name: "Luma: invite past guests", Set: "all", From: -30, To: -10, Repeat: "weekly", Links: []string{"luma"},
		How: "Invite the past guests of the same city (or, for Conf42, of the same topic) with Luma's \"Invite past guests\"."},
	{ID: "lu-blast", Reach: reachMorning, Short: "Luma blast", Where: "Luma", Name: "Luma: blast to invited guests", Set: "all", From: -9, To: -5, Links: []string{"luma"},
		How: "Send a blast to the people who were invited and haven't accepted yet."},
	{ID: "lu-newsletter", Reach: reachMorning, Short: "Luma newsletter", Where: "Luma", Name: "Luma: calendar newsletter", Set: "all", From: -9, To: -5, Links: []string{"luma"},
		How: "Send the Luma calendar newsletter about the event."},
	{ID: "lu-reminder", Reach: reachMorning, Short: "Luma reminder", Where: "Luma", Name: "Luma: reminder blast", Set: "all", From: -1, To: -1, Links: []string{"luma"},
		How: "The day before: a short reminder blast to everyone registered (where, when, what to bring)."},
	{ID: "lu-thanks", Reach: reachMorning, Short: "Luma thank-you", Where: "Luma", Name: "Luma: thank-you blast", Set: "all", From: 1, To: 3, Links: []string{"luma"},
		How: "A short thank-you blast to the guests after the event."},

	// Generic: no event.
	{ID: "g-follow-sreday", Short: "LinkedIn follow invites", Where: "Company LinkedIn", Per30: 50, Unit: "invites", Max: 250, Name: "Invite people to follow SREday (limit 250)", Set: "generic", Brand: "sreday", Repeat: "weekly", How: howFollow},
	{ID: "g-follow-conf42", Short: "LinkedIn follow invites", Where: "Company LinkedIn", Per30: 50, Unit: "invites", Max: 250, Name: "Invite people to follow Conf42 (limit 250)", Set: "generic", Brand: "conf42", Repeat: "weekly", How: howFollow},
	{ID: "g-follow-llmday", Short: "LinkedIn follow invites", Where: "Company LinkedIn", Per30: 50, Unit: "invites", Max: 100, Name: "Invite people to follow LLMday (limit 100)", Set: "generic", Brand: "llmday", Repeat: "weekly", How: howFollow},
	{ID: "g-follow-platformday", Short: "LinkedIn follow invites", Where: "Company LinkedIn", Per30: 50, Unit: "invites", Max: 100, Name: "Invite people to follow PLATFORMday (limit 100)", Set: "generic", Brand: "platformday", Repeat: "weekly", How: howFollow},
	{ID: "g-outreach", Short: "Speaker outreach", Where: "LinkedIn / email", Per30: 10, Unit: "speakers", Reach: reachMorning, Name: "Speaker outreach", Set: "generic", Repeat: "daily", Minutes: 120},
	{ID: "g-newsletter", Reach: reachMorning, Short: "Newsletter", Name: "Newsletter", Set: "generic", Repeat: "weekly", Minutes: 90},
	{ID: "g-meetup", Reach: reachMorning, Short: "Meetup blast", Where: "Meetup", Name: "Meetup blast", Set: "generic", Repeat: "weekly", Minutes: 30},
	{ID: "g-community", Reach: reachMorning, Short: "Community post", Where: "WhatsApp / Discord", Name: "Community post (WhatsApp / Discord)", Set: "generic", Repeat: "weekly", Minutes: 30},
	{ID: "g-promo-posts", Short: "Promo posts", Where: "Personal LinkedIn", Per30: 1, Unit: "posts", Reach: reachPost, Name: "Promo posts, one event each", Set: "generic", Repeat: "weekly",
		How: "Two posts a week per account (Monday and Wednesday are best): one event per post, its link and what it is."},
	{ID: "g-replies", Short: "Reply to messages", Where: "Personal LinkedIn", Name: "Answer the replies to our outreach", Set: "generic", Repeat: "weekly",
		How: "Answer by name, with the ready messages. Two messages each way is enough: stop when it turns confusing or rude."},
	{ID: "g-cfp-check", Short: "CFP check", Where: "cfp.ninja", Name: "Check the CFPs for strong speakers and full lineups", Set: "generic", Repeat: "weekly", Link: "https://cfp.ninja"},
	{ID: "g-c42-session", Short: "Thursday session", Brand: "conf42", Name: "Host the Conf42 Thursday session", Set: "generic", Repeat: "weekly"},
	{ID: "g-c42-testimonial", Short: "Testimonial post", Brand: "conf42", Where: "Company LinkedIn", Reach: reachPost, Name: "Post a speaker's testimonial", Set: "generic", Repeat: "weekly", Link: "https://www.conf42.com/testimonials"},
	{ID: "g-c42-podcast", Short: "Podcast post", Brand: "conf42", Where: "Company LinkedIn", Reach: reachPost, Name: "Post a podcast episode", Set: "generic", Repeat: "weekly", Link: "https://www.conf42.com/podcast"},
	{ID: "g-game", Short: "CFP game post", Where: "Company LinkedIn", Reach: reachPost, Name: "Post the cfp.ninja game", Set: "generic", Repeat: "weekly", Link: "https://cfp.ninja/game"},
	{ID: "g-catchup", Short: "Catch-up call", Name: "Catch-up call", Set: "generic", Repeat: "weekly", Minutes: 30,
		How: "A call to go through the week: what is done, what is stuck, what comes next."},
	{ID: "g-admin", Short: "Admin / other", Name: "Admin / other", Set: "generic", Repeat: "daily", Minutes: 60},

	// Reliaburger: a project, not a conference. Posting and advocating for reliaburger.com.
	{ID: "rb-release", Tab: "reliaburger", Brand: "reliaburger", Short: "Release post", Where: "LinkedIn", Reach: reachPost, Name: "Post the new release", Set: "generic", Repeat: "weekly", Link: "https://github.com/reliaburger/reliaburger/blob/main/docs/release-log.md",
		How: "What the latest release brings, in two or three plain lines from the release log, and the link."},
	{ID: "rb-compare", Tab: "reliaburger", Brand: "reliaburger", Short: "Comparison post", Where: "LinkedIn", Reach: reachPost, Name: "Post one comparison (Kubernetes, Nomad, k3s, Docker Compose...)", Set: "generic", Repeat: "weekly", Link: "https://reliaburger.com/compare/",
		How: "One comparison page per post: the one honest difference that matters most, and the link."},
	{ID: "rb-demo", Tab: "reliaburger", Brand: "reliaburger", Short: "Demo post", Where: "LinkedIn", Reach: reachPost, Name: "Post a terminal demo", Set: "generic", Repeat: "weekly", Link: "https://reliaburger.com/",
		How: "One of the recorded demos from the website (the tour, the agent ones, the job throughput), with a line on what it shows."},
	{ID: "rb-feature", Tab: "reliaburger", Brand: "reliaburger", Short: "Feature post", Where: "LinkedIn", Reach: reachPost, Name: "Post one feature", Set: "generic", Repeat: "weekly", Link: "https://reliaburger.com/features",
		How: "One feature per post, in plain words: what it replaces and why it is simpler."},
	{ID: "rb-agents", Tab: "reliaburger", Brand: "reliaburger", Short: "Agents post", Where: "LinkedIn", Reach: reachPost, Name: "Post about running it with AI agents", Set: "generic", Repeat: "weekly", Link: "https://reliaburger.com/agents"},
	{ID: "rb-book", Tab: "reliaburger", Brand: "reliaburger", Short: "Book chapter post", Where: "LinkedIn", Reach: reachPost, Name: "Post a chapter of \"Building Reliaburger\"", Set: "generic", Repeat: "weekly", Link: "https://github.com/reliaburger/reliaburger/tree/main/docs/book",
		How: "One chapter per post: what the reader builds in it, and the link."},
	{ID: "rb-testers", Tab: "reliaburger", Brand: "reliaburger", Short: "Tester outreach", Where: "Personal LinkedIn", Per30: 10, Unit: "people", Reach: reachMorning, Name: "Invite engineers to try it and leave feedback", Set: "generic", Repeat: "daily", Link: "https://reliaburger.com/feedback",
		How: "Message engineers who run their own servers or small clusters: a short, friendly ask to try it and say what they think on the feedback page."},
	{ID: "rb-communities", Tab: "reliaburger", Brand: "reliaburger", Short: "Community post", Where: "Reddit / Discord / Slack", Name: "Share it where engineers talk", Set: "generic", Repeat: "weekly", Link: "https://reliaburger.com/",
		How: "One community at a time, in its own tone and by its rules: what it is, why it exists, the link. Answer the questions that follow."},
	{ID: "rb-replies", Tab: "reliaburger", Brand: "reliaburger", Short: "Reply to comments", Name: "Answer comments and questions about Reliaburger", Set: "generic", Repeat: "weekly"},
	{ID: "rb-workshop", Tab: "reliaburger", Brand: "reliaburger", Short: "Workshop post", Where: "LinkedIn", Reach: reachPost, Name: "Post about the next Reliaburger workshop or talk", Set: "generic", Repeat: "weekly", Link: "https://reliaburger.com/"},
}

var tabs = []struct{ Key, Name string }{
	{"generic", "General"}, {"sreday", "SREday"}, {"llmday", "LLMday"}, {"platformday", "PLATFORMday"}, {"conf42", "Conf42"}, {"reliaburger", "Reliaburger"},
}

// flatTabs have no events: their tasks are one list (Generic, and
// Reliaburger, which is a project, not a conference).
var flatTabs = map[string]bool{"generic": true, "reliaburger": true}

func validTab(k string) bool {
	for _, t := range tabs {
		if t.Key == k {
			return true
		}
	}
	return false
}

// startMinutes: every mission lands on the board as half an hour; Mark
// sizes it from there (Marek: "all missions start with 30 minutes").
const startMinutes = 30

// missions is the catalogue, without what is parked, plus the ones added by
// hand.
func (s *Server) missions() []Mission {
	out := make([]Mission, 0, len(catalogue)+len(s.st.custom))
	for _, m := range catalogue {
		if !m.Parked {
			out = append(out, m)
		}
	}
	out = append(out, s.st.custom...)
	for i := range out {
		out[i].Minutes = startMinutes
		if m := s.learned.Minutes[out[i].ID]; m > 0 {
			out[i].Minutes = m // a weekly review found its usual length
		}
	}
	return out
}

func (s *Server) mission(id string) (Mission, bool) {
	for _, m := range s.missions() {
		if m.ID == id {
			return m, true
		}
	}
	return Mission{}, false
}

// fits: the mission is offered for events of this brand.
func (m Mission) fits(brand string) bool {
	switch m.Set {
	case "all":
		return true
	case "inperson":
		return brand != "conf42"
	case "conf42":
		return brand == "conf42"
	case "custom":
		return m.Tab == brand
	}
	return false
}

// family: a task shared by every brand is binned per family (Marek
// 2026-11-29): binned on an in-person brand it goes from SREday, LLMday
// and PLATFORMday and stays on Conf42, and the other way round. Any other
// task lives in one family only: "".
func (m Mission) family(brand string) string {
	if m.Set != "all" || brand == "" {
		return ""
	}
	if brand == "conf42" {
		return "conf42"
	}
	return "inperson"
}

func (m Mission) generic() bool { return m.Set == "generic" || m.Set == "custom" && flatTabs[m.Tab] }

// tab: the flat tab a task with no event is listed on.
func (m Mission) tab() string {
	if m.Tab != "" {
		return m.Tab
	}
	return "generic"
}

// window is the mission's days for an event. A custom mission is open for
// as long as the event is listed.
func (m Mission) window(ev Event) (from, to time.Time) {
	day, end := parseDay(ev.Day), parseDay(ev.EndDay)
	switch {
	case m.Set == "custom":
		return day.AddDate(0, 0, -400), end
	case m.Monday:
		mon := day.AddDate(0, 0, -int((day.Weekday()+6)%7))
		return mon, mon
	case m.From > 0:
		return end.AddDate(0, 0, m.From), end.AddDate(0, 0, m.To)
	}
	return day.AddDate(0, 0, m.From), day.AddDate(0, 0, m.To)
}

// status says whether the mission is offered for the event in the week
// starting mon: "due" (its window touches the week), "late" (window gone,
// event still ahead), "later" (window not open yet) or "" (not offered:
// the event is over, or the after-event window has closed).
func (m Mission) status(ev Event, mon, today time.Time) string {
	from, to := m.window(ev)
	sun := mon.AddDate(0, 0, 6)
	after := m.From > 0
	day, end := parseDay(ev.Day), parseDay(ev.EndDay)
	if !after && (day.Before(mon) || end.Before(today)) {
		return "" // the event has started: nothing left to prepare
	}
	if after && to.Before(today) {
		return ""
	}
	switch {
	case to.Before(mon):
		if after {
			return ""
		}
		return "late"
	case from.After(sun):
		return "later"
	}
	return "due"
}

// links builds the mission's chips for an event from the pages the
// websites build for it.
func (m Mission) links(ev Event) []Link {
	var out []Link
	add := func(label, u string) {
		if u != "" {
			out = append(out, Link{label, u})
		}
	}
	c42 := ev.Brand == "conf42"
	teasers := ev.URL + "teasers/"
	if c42 {
		teasers = ev.URL + "/teasers"
	}
	for _, k := range m.Links {
		switch k {
		case "event":
			add("Event page", ev.URL)
		case "blog":
			add("Blog", ev.Base+"blog")
		case "teasers":
			add("Teasers", teasers)
		case "carousel":
			add("Carousel", teasers+"#carousel")
		case "thumbs":
			add("Speaker cards", teasers+"#thumbnails")
		case "cfp":
			add("CFP", ev.CFP)
		case "luma":
			if c42 {
				add("Luma", ev.Luma)
			} else if ev.Luma != "" {
				add("Luma", "https://lu.ma/event/manage/"+ev.Luma)
			}
		case "record":
			add("Record page", ev.Base+"record")
		case "factory":
			add("Factory", ev.URL+"/factory")
		}
		if c42 {
			continue
		}
		switch k {
		case "fasttrack":
			add("Fast track", ev.URL+"fasttrack/")
		case "onboarding":
			add("Onboarding", ev.URL+"onboarding/")
		case "communityhero":
			add("Community Hero", ev.URL+"communityhero/")
		case "status":
			add("Status page", ev.Base+"status/")
		case "deckdump":
			add("Deck dump", ev.Base+"deckdump/")
		case "mediakit":
			add("Media kit", ev.Base+"mediakit/")
		case "venue":
			add("Venue", ev.URL+"venue/")
		case "ambassadors":
			add("Ambassadors", ev.Base+"ambassadorship/")
		}
	}
	return out
}

// --- The shelf --------------------------------------------------------------

type ShelfItem struct {
	Mission string
	Event   string
	Name    string
	Brand   string
	Minutes string
	Status  string // due late later done ""
	Label   string
	Custom  bool   // added by hand on the shelf
	Full    string // the whole sentence, for the chip's tooltip
	theme   int    // its group on the shelf (sortShelf)
	Group   string // the group name, on the first chip of each group
}

type ShelfEvent struct {
	ID    string
	Name  string
	Short string
	When  string
	On    bool
	Items []ShelfItem
	due   int
}

type ShelfTab struct {
	Key    string
	Name   string
	N      int // missions due or late for the picked event
	Events []ShelfEvent
	Items  []ShelfItem // the generic tab
}

// Themes, in the shelf's order: where the work happens.
var themes = []struct{ key, words, label string }{
	{"linkedin", "linkedin", "LinkedIn"},
	{"email", "email|e-mail|newsletter|mail", "Email"},
	{"community", "whatsapp|discord|reddit|slack|meetup|community", "Community"},
	{"luma", "luma", "Luma"},
	{"cfp", "cfp", "CFP"},
	{"call", "call|session", "Calls"},
}

// theme is the task's place in that order, from where it is done and,
// failing that, its name. Anything else comes last.
func (m Mission) theme() int {
	for _, text := range []string{strings.ToLower(m.Where), strings.ToLower(m.short())} {
		for i, t := range themes {
			for _, w := range strings.Split(t.words, "|") {
				if text != "" && strings.Contains(text, w) {
					return i
				}
			}
		}
	}
	return len(themes)
}

// sortShelf gives every chip a fixed seat (Marek 2026-11-29: "to always
// know where things sit"): tasks added by hand first, as before, then by
// theme (LinkedIn, email, ...), then A to Z. What is due or late shows in
// the chip's colour, not in its place.
func sortShelf(items []ShelfItem) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Custom != b.Custom {
			return a.Custom
		}
		if a.Custom {
			return false // hand-added keep their order, the newest on top
		}
		if a.theme != b.theme {
			return a.theme < b.theme
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	// A small label in front of each group says what the group is.
	last := ""
	for i := range items {
		g := "Other"
		if items[i].Custom {
			g = "Added"
		} else if items[i].theme < len(themes) {
			g = themes[items[i].theme].label
		}
		items[i].Group = ""
		if g != last {
			items[i].Group, last = g, g
		}
	}
}

// doneBy finds who finished a once-per-event mission, in any week.
func (s *Server) doneBy(mission, event string) (who string, at time.Time) {
	for _, w := range s.st.weeks {
		for _, t := range w.Tasks {
			if t.Done && t.Mission == mission && t.Event == event && t.DoneAt.After(at) {
				p, _ := s.st.person(w.Person)
				who, at = p.Name, t.DoneAt
			}
		}
	}
	return
}

// shelf builds the tabs for the week starting mon.
func (s *Server) shelf(mon, now time.Time) []ShelfTab {
	today := dateOf(now, s.tz)
	// Binned in this week or an earlier one: no longer on the shelf (this
	// week's sit in the bin under it).
	gone := map[string]bool{}
	for _, b := range s.st.bins {
		if b.Week <= weekID(mon) {
			gone[b.Mission+"/"+b.Family] = true
		}
	}
	// Missions added by hand come first, the newest on top (Marek
	// 2026-11-29), then the catalogue.
	cat := s.missions()
	all := make([]Mission, 0, len(cat))
	for i := len(cat) - 1; i >= 0; i-- {
		if cat[i].Set == "custom" {
			all = append(all, cat[i])
		}
	}
	for _, m := range cat {
		if m.Set != "custom" {
			all = append(all, m)
		}
	}
	events := s.events.Get(now)
	// A task that belongs to one brand (its LinkedIn follow invites, Conf42's
	// Thursday session) is listed with that brand's events, not on Generic
	// (Marek 2026-11-29). It stays on Generic only while the brand has no
	// event to show it under.
	hasEvents := map[string]bool{}
	for _, ev := range events {
		hasEvents[ev.Brand] = true
	}
	ofBrand := func(m Mission) bool {
		return m.generic() && m.tab() == "generic" && m.Brand != "" && !flatTabs[m.Brand] && hasEvents[m.Brand]
	}
	var out []ShelfTab
	for _, tb := range tabs {
		tab := ShelfTab{Key: tb.Key, Name: tb.Name}
		if flatTabs[tb.Key] {
			for _, m := range all {
				if m.generic() && m.tab() == tb.Key && !gone[m.ID+"/"] && !ofBrand(m) {
					brand := m.Brand
					if brand == "" {
						brand = "generic"
					}
					name := m.short()
					if m.Brand != "" && m.Short != "" && tb.Key == "generic" {
						name += ": " + brandNames[m.Brand] // the pill says it underneath; a chip has one line
					}
					tab.Items = append(tab.Items, ShelfItem{Mission: m.ID, Name: name, Full: m.Name, Brand: brand, Minutes: fmtMin(m.Minutes), Custom: m.Set == "custom", theme: m.theme()})
				}
			}
			sortShelf(tab.Items)
			out = append(out, tab)
			continue
		}
		picked := false
		for _, ev := range events {
			if ev.Brand != tb.Key {
				continue
			}
			se := ShelfEvent{ID: ev.ID, Name: ev.Name, Short: shortEvent(ev.Brand, ev.Name), When: whenLabel(ev, today)}
			for _, m := range all {
				if !m.fits(ev.Brand) || gone[m.ID+"/"] || gone[m.ID+"/"+m.family(ev.Brand)] {
					continue
				}
				st := m.status(ev, mon, today)
				if st == "" {
					continue
				}
				it := ShelfItem{Mission: m.ID, Event: ev.ID, Name: m.short(), Full: m.Name, Brand: ev.Brand, Minutes: fmtMin(m.Minutes), Status: st, Custom: m.Set == "custom", theme: m.theme()}
				from, to := m.window(ev)
				switch st {
				case "late":
					it.Label = "late, was due " + to.Format("2 Jan")
				case "later":
					it.Label = "from " + from.Format("2 Jan")
				}
				if m.Repeat == "" && m.Set != "custom" {
					if who, at := s.doneBy(m.ID, ev.ID); who != "" {
						it.Status, it.Label = "done", "done by "+who+", "+at.In(s.tz).Format("2 Jan")
					}
				}
				if it.Status == "due" || it.Status == "late" {
					se.due++
				}
				se.Items = append(se.Items, it)
			}
			if len(se.Items) == 0 {
				continue
			}
			// The brand's own weekly tasks sit with every one of its events.
			for _, m := range all {
				if ofBrand(m) && m.Brand == ev.Brand && !gone[m.ID+"/"] {
					se.Items = append(se.Items, ShelfItem{Mission: m.ID, Name: m.short(), Full: m.Name, Brand: ev.Brand, Minutes: fmtMin(m.Minutes), theme: m.theme()})
				}
			}
			sortShelf(se.Items)
			// The closest event still ahead of this week is picked.
			if !picked && !parseDay(ev.EndDay).Before(mon) {
				se.On, picked = true, true
				tab.N = se.due
			}
			tab.Events = append(tab.Events, se)
		}
		if !picked && len(tab.Events) > 0 {
			tab.Events[len(tab.Events)-1].On = true
			tab.N = tab.Events[len(tab.Events)-1].due
		}
		out = append(out, tab)
	}
	return out
}

func whenLabel(ev Event, today time.Time) string {
	day, end := parseDay(ev.Day), parseDay(ev.EndDay)
	n := int(day.Sub(today).Hours() / 24)
	switch {
	case end.Before(today):
		return "done " + day.Format("2 Jan")
	case !day.After(today):
		return "today"
	case n == 1:
		return "tomorrow"
	}
	_ = n
	return day.Format("2 Jan 2006")
}

// --- Hints -----------------------------------------------------------------

var dayNames = [5]string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday"}

// hintLines are the lines of the hint box beside the Tasks tabs: short
// warnings about the week on screen, nothing to click. Plain rules.
func (s *Server) hintLines(w *Week, mon, now time.Time) []string {
	var out []string
	seen := map[string]bool{}
	add := func(h string) {
		if !seen[h] && len(out) < 8 {
			seen[h] = true
			out = append(out, h)
		}
	}
	// The same task on more than one person's week.
	for _, t := range w.Tasks {
		names := []string{}
		for _, p := range s.st.people {
			for _, o := range s.st.week(p.ID, w.ID).Tasks {
				if o.Mission == t.Mission && o.Event == t.Event {
					names = append(names, p.Name)
					break
				}
			}
		}
		what := t.Name
		if full := fullEvent(t.Event, t.EventName); full != "" {
			what += " (" + full + ")"
		}
		if len(names) > 1 {
			add("Same task assigned to " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + ": " + what)
		}
		if m, ok := s.mission(t.Mission); ok && m.Repeat == "" && t.Event != "" && !t.Done {
			if who, at := s.doneBy(t.Mission, t.Event); who != "" {
				add(what + " was already done by " + who + " " + agoWeeks(at, mon))
			}
		}
	}
	// Events close to this week with due tasks on nobody's week (the two nearest).
	today := dateOf(now, s.tz)
	planned := map[string]bool{}
	for _, p := range s.st.people {
		for _, t := range s.st.week(p.ID, w.ID).Tasks {
			planned[t.Mission+"|"+t.Event] = true
		}
	}
	lines := 0
	for _, ev := range s.events.Get(now) {
		n := int(parseDay(ev.Day).Sub(mon).Hours() / 24)
		if n < 0 || n > 13 || lines >= 2 {
			continue
		}
		if parseDay(ev.EndDay).Before(today) {
			continue // over: nothing about it to plan any more
		}
		open := 0
		for _, m := range s.missions() {
			if !m.fits(ev.Brand) || m.Set == "custom" || m.Repeat != "" || planned[m.ID+"|"+ev.ID] || m.status(ev, mon, today) != "due" {
				continue
			}
			if who, _ := s.doneBy(m.ID, ev.ID); who == "" {
				open++
			}
		}
		if open > 0 {
			add(fmt.Sprintf("%s is on %s: %d due %s on nobody's week", ev.Name, parseDay(ev.Day).Format("Mon 2 Jan"), open, plural(open, "task", "tasks")))
			lines++
		}
	}
	return out
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func agoWeeks(at, mon time.Time) string {
	n := int(mon.Sub(dateOf(at, time.UTC)).Hours()/24+6) / 7
	switch {
	case n <= 0:
		return "this week"
	case n == 1:
		return "last week"
	}
	return fmt.Sprintf("%d weeks ago", n)
}

// shortEvent drops the brand from an event's name: the colour says it.
func shortEvent(brand, name string) string {
	return strings.TrimPrefix(name, brandNames[brand]+" ")
}
