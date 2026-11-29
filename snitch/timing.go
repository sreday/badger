package snitch

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Time-sensitive missions (Marek 2026-11-29): outreach has to land when
// people can answer, not while they sleep or have dinner. A mission's
// Reach is that moment in the audience's own time; when it is placed, it
// becomes the worker's own time for that day (Task.TimeAt).

// cityZones: the cities the websites run events in (and a few more), as
// they appear in event names ("SREday Campinas").
var cityZones = map[string]string{
	"london": "Europe/London", "dublin": "Europe/Dublin", "amsterdam": "Europe/Amsterdam", "paris": "Europe/Paris",
	"berlin": "Europe/Berlin", "hamburg": "Europe/Berlin", "munich": "Europe/Berlin", "frankfurt": "Europe/Berlin",
	"warsaw": "Europe/Warsaw", "katowice": "Europe/Warsaw", "krakow": "Europe/Warsaw", "wroclaw": "Europe/Warsaw", "gdansk": "Europe/Warsaw",
	"prague": "Europe/Prague", "vienna": "Europe/Vienna", "zurich": "Europe/Zurich", "madrid": "Europe/Madrid",
	"barcelona": "Europe/Madrid", "lisbon": "Europe/Lisbon", "milan": "Europe/Rome", "rome": "Europe/Rome",
	"brussels": "Europe/Brussels", "copenhagen": "Europe/Copenhagen", "stockholm": "Europe/Stockholm", "oslo": "Europe/Oslo",
	"helsinki": "Europe/Helsinki", "bucharest": "Europe/Bucharest", "athens": "Europe/Athens", "istanbul": "Europe/Istanbul",
	"tel aviv": "Asia/Jerusalem", "dubai": "Asia/Dubai", "chennai": "Asia/Kolkata", "bengaluru": "Asia/Kolkata",
	"bangalore": "Asia/Kolkata", "mumbai": "Asia/Kolkata", "pune": "Asia/Kolkata", "hyderabad": "Asia/Kolkata",
	"delhi": "Asia/Kolkata", "singapore": "Asia/Singapore", "tokyo": "Asia/Tokyo", "sydney": "Australia/Sydney",
	"melbourne": "Australia/Melbourne", "new york": "America/New_York", "nyc": "America/New_York", "boston": "America/New_York",
	"toronto": "America/Toronto", "chicago": "America/Chicago", "dallas": "America/Chicago", "austin": "America/Chicago",
	"denver": "America/Denver", "san francisco": "America/Los_Angeles", "sf": "America/Los_Angeles", "seattle": "America/Los_Angeles",
	"los angeles": "America/Los_Angeles", "vancouver": "America/Vancouver", "campinas": "America/Sao_Paulo",
	"sao paulo": "America/Sao_Paulo", "são paulo": "America/Sao_Paulo", "mexico city": "America/Mexico_City",
	"cape town": "Africa/Johannesburg", "johannesburg": "Africa/Johannesburg", "nairobi": "Africa/Nairobi", "lagos": "Africa/Lagos",
}

// zoneOf reads a place typed on the board ("NYC", "London", "Tel Aviv
// time", "Europe/Paris") as a clock: its zone and the short name to show.
func zoneOf(text string) (zone, place string, ok bool) {
	raw := strings.TrimSpace(text)
	low := strings.TrimSpace(strings.TrimSuffix(strings.ToLower(raw), "time"))
	if z, found := cityZones[low]; found {
		switch low {
		case "nyc", "new york":
			return z, "NYC", true
		case "sf", "san francisco":
			return z, "SF", true
		}
		words := strings.Fields(low)
		for i, w := range words {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
		return z, strings.Join(words, " "), true
	}
	switch low {
	case "utc", "gmt":
		return "UTC", "UTC", true
	case "uk":
		return "Europe/London", "UK", true
	}
	if strings.Contains(raw, "/") {
		if _, err := time.LoadLocation(raw); err == nil {
			return raw, strings.ReplaceAll(raw[strings.LastIndexByte(raw, '/')+1:], "_", " "), true
		}
	}
	return "", "", false
}

// audience: whose clock a task goes by. An in-person event: its city.
// Conf42 (online) and generic ones: New York, whose morning is Europe's
// afternoon, so one slot reaches both sides.
func audience(t *Task) (zone, place string) {
	if t.Brand != "conf42" && t.EventName != "" {
		city := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t.EventName, brandNames[t.Brand])))
		for len(city) > 0 {
			if z, p, ok := zoneOf(city); ok {
				return z, p
			}
			i := strings.LastIndexByte(city, ' ') // "london q4" -> "london"
			if i < 0 {
				break
			}
			city = city[:i]
		}
	}
	return "America/New_York", "NYC"
}

// setReach makes a freshly placed task time-sensitive when its kind has a
// best hour (Mission.Reach): that hour on its audience's clock.
func setReach(t *Task, reach int) {
	if reach <= 0 {
		return
	}
	t.TimeOn, t.TimeAt = true, reach
	t.TimeZone, t.TimePlace = audience(t)
}

// taskInstant: the moment a time-sensitive task is for, on its day.
func taskInstant(t *Task, date time.Time, worker *time.Location) time.Time {
	loc := worker
	if t.TimeZone != "" {
		if l, err := time.LoadLocation(t.TimeZone); err == nil {
			loc = l
		}
	}
	y, m, d := date.Date()
	return time.Date(y, m, d, t.TimeAt/60, t.TimeAt%60, 0, 0, loc)
}

// localClock: that moment on the worker's own clock, "14:00", with the
// day when it falls on another one there.
func localClock(t *Task, date time.Time, worker *time.Location) string {
	if !t.TimeOn {
		return ""
	}
	at := taskInstant(t, date, worker).In(worker)
	out := at.Format("15:04")
	if at.Day() != date.Day() {
		out += " on " + at.Format("Monday")
	}
	return out
}

func clockText(min int) string { return fmt.Sprintf("%02d:%02d", min/60%24, min%60) }

// parseClock reads "HH:MM".
func parseClock(s string) (int, bool) {
	var h, m int
	if _, err := fmt.Sscanf(strings.TrimSpace(s), "%d:%d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// calendarURL: a Google Calendar event at the mission's time on its day,
// as long as the mission, with the note and the link in it.
func calendarURL(t *Task, date time.Time, worker *time.Location) string {
	if !t.TimeOn {
		return ""
	}
	from := taskInstant(t, date, worker).UTC()
	to := from.Add(time.Duration(max(t.Minutes, 15)) * time.Minute)
	title := t.Name
	if t.EventName != "" {
		title += " (" + t.EventName + ")"
	}
	var det []string
	if t.TimePlace != "" {
		det = append(det, "Time-sensitive: "+clockText(t.TimeAt)+" "+t.TimePlace+" time.")
	}
	if t.Note != "" {
		det = append(det, t.Note)
	}
	if len(t.Links) > 0 {
		det = append(det, t.Links[0].URL)
	}
	q := url.Values{"action": {"TEMPLATE"}, "text": {title}, "dates": {from.Format("20060102T150405Z") + "/" + to.Format("20060102T150405Z")}, "details": {strings.Join(det, "\n\n")}}
	return "https://calendar.google.com/calendar/render?" + q.Encode()
}

// cleanLink reads a link typed on the note tab: a web address, with or
// without https://. ok is false for anything else.
func cleanLink(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || !strings.Contains(u.Host, ".") || len(s) > 600 {
		return "", false
	}
	return s, true
}

// linkText is the link as the strip shows it: without https://.
func linkText(s string) string {
	return strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
}

// timeNote: the time-sensitive mark as Claude reads it.
func timeNote(t *Task) string {
	if !t.TimeOn {
		return ""
	}
	if t.TimePlace != "" {
		return clockText(t.TimeAt) + " " + t.TimePlace + " time"
	}
	return clockText(t.TimeAt)
}

// short is the mission's gist for the pill; one added by hand has only its name.
func (m Mission) short() string {
	if m.Short != "" {
		return m.Short
	}
	return m.Name
}

// dress fills what the pill and the note tab show beyond the task itself:
// the gist, where the work happens and how many, scaled to the length.
func (s *Server) dress(v *taskView) {
	t := v.Task
	v.Pill = t.Name
	m, ok := s.mission(t.Mission)
	if ok {
		v.Pill, v.Where, v.Unit, v.Max = m.short(), m.Where, m.Unit, m.Max
		if v.Full == "" && m.Brand != "" {
			v.Full = brandNames[m.Brand] // "LinkedIn follow invites" says whose page underneath
		}
	}
	// No shadow of a doubt where it happens (the name or the link already
	// says it): the place stays blank (Marek 2026-11-29).
	if w := strings.ToLower(v.Where); w != "" {
		link := ""
		if len(t.Links) > 0 {
			link = strings.ToLower(t.Links[0].URL)
		}
		if strings.Contains(strings.ToLower(v.Pill), w) || strings.Contains(link, w) {
			v.Where = ""
		}
	}
	if t.Where != "" {
		v.Where = t.Where
	}
	v.Qty = s.quantity(t, m)
}

// quantity: the task's own rate, else the one the operator last set for
// the mission, else the catalogue's; times the length, up to the limit.
func (s *Server) quantity(t *Task, m Mission) int {
	rate := t.QtyRate
	if rate == 0 {
		rate = s.st.rates[t.Mission]
	}
	if rate == 0 {
		rate = m.Per30
	}
	n := int(rate*float64(t.Minutes)/30 + .5)
	if m.Max > 0 && n > m.Max {
		n = m.Max
	}
	return n
}

// placeOpt is one city in the note tab's "whose clock" list.
type placeOpt struct {
	Name string
	On   bool
}

// eventCities: the cities we run events in (from the events listed now),
// with NYC and London, which the online ones go by. A to Z.
func (s *Server) eventCities(now time.Time) []string {
	seen := map[string]bool{"NYC": true, "London": true}
	for _, ev := range s.events.Get(now) {
		if ev.Brand == "conf42" {
			continue
		}
		if _, place := audience(&Task{Brand: ev.Brand, EventName: ev.Name}); place != "" {
			seen[place] = true
		}
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// placeOpts: the list for one task, with its own place picked: the one it
// was given, or the one its audience is in when it has none yet.
func placeOpts(t *Task, cities []string) []placeOpt {
	own := t.TimePlace
	if own == "" {
		_, own = audience(t)
	}
	out := make([]placeOpt, 0, len(cities)+1)
	found := false
	for _, c := range cities {
		out = append(out, placeOpt{c, c == own})
		found = found || c == own
	}
	if !found {
		out = append([]placeOpt{{own, true}}, out...)
	}
	return out
}
