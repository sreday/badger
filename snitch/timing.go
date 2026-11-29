package snitch

import (
	"fmt"
	"net/url"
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

// audience: where the people a mission reaches out to are. An in-person
// event: its city. Conf42 (online) and generic outreach: New York, whose
// morning is Europe's afternoon, so one slot answers on both sides.
func audience(t *Task) (*time.Location, string) {
	if t.Brand != "conf42" && t.EventName != "" {
		city := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(t.EventName, brandNames[t.Brand])))
		for len(city) > 0 {
			if z, ok := cityZones[city]; ok {
				if loc, err := time.LoadLocation(z); err == nil {
					return loc, strings.TrimSpace(t.EventName[len(brandNames[t.Brand]):])
				}
			}
			i := strings.LastIndexByte(city, ' ') // "london q4" -> "london"
			if i < 0 {
				break
			}
			city = city[:i]
		}
	}
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		return nil, ""
	}
	return loc, "New York"
}

// setReach makes a freshly placed outreach mission time-sensitive: its
// Reach in the audience's time, as the worker's own time on that date.
func setReach(t *Task, reach int, worker *time.Location, date time.Time) {
	if reach <= 0 {
		return
	}
	loc, place := audience(t)
	if loc == nil {
		return
	}
	y, m, d := date.Date()
	at := time.Date(y, m, d, reach/60, reach%60, 0, 0, loc).In(worker)
	t.TimeOn, t.TimeAt = true, at.Hour()*60+at.Minute()
	t.TimeWhy = fmt.Sprintf("%s in %s", clockText(reach), place)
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
	y, m, d := date.Date()
	from := time.Date(y, m, d, t.TimeAt/60, t.TimeAt%60, 0, 0, worker).UTC()
	to := from.Add(time.Duration(max(t.Minutes, 15)) * time.Minute)
	title := t.Name
	if t.EventName != "" {
		title += " (" + t.EventName + ")"
	}
	var det []string
	if t.TimeWhy != "" {
		det = append(det, "Time-sensitive: "+t.TimeWhy+".")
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
	if t.TimeWhy != "" {
		return clockText(t.TimeAt) + " (" + t.TimeWhy + ")"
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
