package snap

import (
	"fmt"
	"html"
	"html/template"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The mail dashboard, GET /admin/mail (Marek 2026-12-06: "keep it extremely
// simple - get rid of all the superfluous text, just show me graphs and
// alerts - a much more crude style, without any beauty"). Drawn on the
// server: plain SVG, a <title> on every mark for the hover value, no script.

var dashColors = map[string]string{
	"ontime": "#2a2", "late": "#e90", "notneeded": "#bbb", "missed": "#d00", "failed": "#d00", "waiting": "#9cf",
	"sent": "#36c", "fail": "#d00",
}

var dashStateWord = map[string]string{
	"ontime": "on time", "late": "late", "notneeded": "not needed", "missed": "missed", "failed": "failed", "waiting": "coming up",
}

type dashDue struct {
	Event, Flow, Due, State, Word, Note, Run string
}

type dashTrig struct {
	Source, When, Result string
	Bad                  bool
}

func (s *Server) handleMailDash(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("d"))
	switch days {
	case 1, 7, 14, 30:
	default:
		days = 14
	}
	now := s.now()
	tz := s.tz
	if tz == nil {
		tz = time.UTC
	}
	// Day buckets, oldest first, in Snap's time zone.
	n := days
	if n < 2 {
		n = 2
	}
	today := time.Date(now.In(tz).Year(), now.In(tz).Month(), now.In(tz).Day(), 0, 0, 0, 0, tz)
	var labels []string
	start := today.AddDate(0, 0, -(n - 1))
	for i := 0; i < n; i++ {
		labels = append(labels, start.AddDate(0, 0, i).Format("2 Jan"))
	}
	bucket := func(t time.Time) int {
		lt := t.In(tz)
		d := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, tz)
		i := int(d.Sub(start).Hours()/24 + 0.5)
		if i < 0 || i >= n {
			return -1
		}
		return i
	}

	// What was due.
	m := &s.mail
	m.mu.Lock()
	var items []dueItem
	for _, it := range m.due {
		items = append(items, *it)
	}
	trig := map[string]trigState{}
	for k, v := range m.trig {
		trig[k] = v
	}
	checks := map[string][]time.Time{}
	for k, v := range m.checks {
		checks[k] = append([]time.Time(nil), v...)
	}
	every := map[string]int{}
	for k, f := range m.flows {
		every[k] = f.Every
	}
	m.mu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].Due.Before(items[j].Due) })

	dueOrder := []string{"ontime", "late", "notneeded", "failed", "missed"}
	dueStack := make([]map[string]int, n)
	for i := range dueStack {
		dueStack[i] = map[string]int{}
	}
	var pts []dashPt
	var dueRows []dashDue
	for _, it := range items {
		if it.State == "waiting" {
			if it.Due.After(now) {
				dueRows = append(dueRows, dashRow(it))
			}
			continue
		}
		b := bucket(it.Due)
		if b < 0 {
			continue
		}
		dueStack[b][it.State]++
		dueRows = append(dueRows, dashRow(it))
		switch it.State {
		case "ontime", "late":
			if !it.At.IsZero() {
				pts = append(pts, dashPt{b, it.At.Sub(it.Due).Minutes(), false, it.Event + ": " + agoShort(it.At.Sub(it.Due)) + " after due"})
			}
		case "missed":
			pts = append(pts, dashPt{b, 0, true, it.Event + ": never sent"})
		}
	}

	// What went out.
	entries := s.mailEntries(now, time.Duration(n)*24*time.Hour)
	sent := make([]map[string]int, n)
	for i := range sent {
		sent[i] = map[string]int{}
	}
	perFlow := map[string][]int{}
	for _, e := range entries {
		b := bucket(e.At)
		if b < 0 {
			continue
		}
		name := mailFlowName(e.Flow)
		switch e.Outcome {
		case "sent", "test":
			sent[b]["sent"]++
			if perFlow[name] == nil {
				perFlow[name] = make([]int, n)
			}
			perFlow[name][b]++
		case "failed":
			sent[b]["fail"]++
		}
	}

	// Snap's starts of the reminder jobs.
	var trigs []dashTrig
	for _, repo := range s.cfg.Repos {
		ts, ok := trig[repo]
		if !ok {
			continue
		}
		res := "started"
		if ts.Err != "" {
			res = ts.Err
		}
		trigs = append(trigs, dashTrig{Source: remindSource(repo), When: ts.At.In(tz).Format("2 Jan 15:04"), Result: res, Bad: ts.Err != ""})
	}

	s.renderDash(w, map[string]any{
		"Base":    s.cfg.Base,
		"Days":    days,
		"Ranges":  []int{1, 7, 14, 30},
		"Now":     now.In(tz).Format("2 Jan 15:04"),
		"Alerts":  s.mailAlerts(now),
		"Due":     template.HTML(stackSVG(labels, dueStack, dueOrder, dueStateLabels())),
		"Sent":    template.HTML(stackSVG(labels, sent, []string{"sent", "fail"}, map[string]string{"sent": "sent", "fail": "failed"})),
		"Delay":   template.HTML(delaySVG(labels, pts)),
		"Flows":   template.HTML(flowsHTML(labels, perFlow)),
		"Checks":  template.HTML(checksHTML(now, checks, every)),
		"DueRows": dueRows,
		"Trigs":   trigs,
	})
}

func dueStateLabels() map[string]string { return dashStateWord }

type dashPt struct {
	Day   int
	Min   float64
	Miss  bool
	Label string
}

func dashRow(it dueItem) dashDue {
	loc := time.UTC
	if t, err := time.Parse("-07:00", it.TZ); err == nil {
		loc = t.Location()
	}
	return dashDue{Event: it.Event, Flow: mailFlowName(it.Flow), Due: it.Due.In(loc).Format("2 Jan 15:04") + " local",
		State: it.State, Word: dashStateWord[it.State], Note: it.Note, Run: it.Run}
}

const dashW, dashH = 600, 180

// stackSVG: one stacked column per day.
func stackSVG(labels []string, data []map[string]int, order []string, names map[string]string) string {
	max := 1
	for _, d := range data {
		t := 0
		for _, v := range d {
			t += v
		}
		if t > max {
			max = t
		}
	}
	max = niceMax(max)
	var b strings.Builder
	L, B, T := 28.0, 16.0, 6.0
	fmt.Fprintf(&b, `<svg viewBox="0 0 %d %d" preserveAspectRatio="none" height="%d">`, dashW, dashH, dashH)
	for _, v := range []int{0, max / 2, max} {
		y := dashH - B - (dashH-B-T)*float64(v)/float64(max)
		fmt.Fprintf(&b, `<line x1="%.0f" x2="%d" y1="%.1f" y2="%.1f" stroke="#eee"/><text x="2" y="%.1f">%d</text>`, L, dashW, y, y, y+3, v)
	}
	bw := (float64(dashW) - L) / float64(len(data))
	for i, d := range data {
		y0 := dashH - B
		var tip []string
		for _, k := range order {
			v := d[k]
			if v == 0 {
				continue
			}
			h := (dashH - B - T) * float64(v) / float64(max)
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="%s"/>`, L+float64(i)*bw+2, y0-h, bw-4, h, dashColors[k])
			y0 -= h
			tip = append(tip, fmt.Sprintf("%s %d", names[k], v))
		}
		if len(tip) == 0 {
			tip = append(tip, "nothing")
		}
		fmt.Fprintf(&b, `<rect x="%.1f" y="0" width="%.1f" height="%.0f" fill="transparent"><title>%s: %s</title></rect>`,
			L+float64(i)*bw, bw, dashH-B, html.EscapeString(labels[i]), html.EscapeString(strings.Join(tip, ", ")))
		if every := len(data)/6 + 1; i%every == 0 || i == len(data)-1 {
			fmt.Fprintf(&b, `<text x="%.1f" y="%d">%s</text>`, L+float64(i)*bw+1, dashH-3, html.EscapeString(labels[i]))
		}
	}
	b.WriteString(`</svg>`)
	return b.String()
}

// delaySVG: minutes after the due time; the band is the send window; x = never sent.
func delaySVG(labels []string, pts []dashPt) string {
	const max = 480.0
	var b strings.Builder
	L, B, T := 34.0, 16.0, 6.0
	sy := func(v float64) float64 {
		if v > max {
			v = max
		}
		return dashH - B - (dashH-B-T)*v/max
	}
	fmt.Fprintf(&b, `<svg viewBox="0 0 %d %d" preserveAspectRatio="none" height="%d">`, dashW, dashH, dashH)
	win := float64((remindTo - remindFrom) * 60)
	fmt.Fprintf(&b, `<rect x="%.0f" y="%.1f" width="%.0f" height="%.1f" fill="#efe"/>`, L, sy(win), float64(dashW)-L, sy(0)-sy(win))
	for _, v := range []float64{0, 120, 240, 480} {
		fmt.Fprintf(&b, `<text x="2" y="%.1f">%.0fh</text>`, sy(v)+3, v/60)
	}
	bw := (float64(dashW) - L) / float64(len(labels))
	for i, p := range pts {
		x := L + float64(p.Day)*bw + bw/2 + float64(i%5*3-6)
		if p.Miss {
			fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" fill="#d00" style="font-size:14px;font-weight:bold">x<title>%s</title></text>`, x-4, sy(max)+10, html.EscapeString(p.Label))
			continue
		}
		col := "#2a2"
		if p.Min > win {
			col = "#e90"
		}
		fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="4" fill="%s"><title>%s</title></circle>`, x, sy(p.Min), col, html.EscapeString(p.Label))
	}
	for _, i := range []int{0, len(labels) / 2, len(labels) - 1} {
		fmt.Fprintf(&b, `<text x="%.1f" y="%d">%s</text>`, L+float64(i)*bw, dashH-3, html.EscapeString(labels[i]))
	}
	b.WriteString(`</svg>`)
	return b.String()
}

// flowsHTML: one row of small columns per flow, the busiest first.
func flowsHTML(labels []string, per map[string][]int) string {
	type row struct {
		name  string
		v     []int
		total int
	}
	var rows []row
	for k, v := range per {
		t := 0
		for _, x := range v {
			t += x
		}
		rows = append(rows, row{k, v, t})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].total != rows[j].total {
			return rows[i].total > rows[j].total
		}
		return rows[i].name < rows[j].name
	})
	if len(rows) == 0 {
		return `<p class="none">nothing sent</p>`
	}
	var b strings.Builder
	b.WriteString(`<table class="fl">`)
	for _, r := range rows {
		mx := 1
		for _, x := range r.v {
			if x > mx {
				mx = x
			}
		}
		w := 260.0 / float64(len(r.v))
		fmt.Fprintf(&b, `<tr><td>%s</td><td><svg width="260" height="20" class="nb">`, html.EscapeString(r.name))
		for i, x := range r.v {
			h := 18 * float64(x) / float64(mx)
			col := "#36c"
			if x == 0 {
				h, col = 1, "#ddd"
			}
			fmt.Fprintf(&b, `<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="%s"><title>%s: %d</title></rect>`, float64(i)*w, 20-h, w-1, h, col, html.EscapeString(labels[i]), x)
		}
		fmt.Fprintf(&b, `</svg></td><td class="n">%d</td></tr>`, r.total)
	}
	b.WriteString(`</table>`)
	return b.String()
}

// checksHTML: every report of the last 48 hours as a tick; red where a job
// with an interval was quiet for more than twice it.
func checksHTML(now time.Time, checks map[string][]time.Time, every map[string]int) string {
	keys := make([]string, 0, len(checks))
	for k := range checks {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ei, ej := every[keys[i]] > 0, every[keys[j]] > 0
		if ei != ej {
			return ei
		}
		return keys[i] < keys[j]
	})
	if len(keys) == 0 {
		return `<p class="none">no reports yet</p>`
	}
	const span = 48 * time.Hour
	from := now.Add(-span)
	sx := func(t time.Time) float64 { return 1000 * float64(t.Sub(from)) / float64(span) }
	var b strings.Builder
	b.WriteString(`<table class="hb">`)
	for _, k := range keys {
		flow, src, _ := strings.Cut(k, "|")
		name := mailFlowName(flow)
		if src != "" {
			name += " · " + src
		}
		fmt.Fprintf(&b, `<tr><td>%s</td><td><svg viewBox="0 0 1000 16" preserveAspectRatio="none" height="16" class="nb">`, html.EscapeString(name))
		ev := time.Duration(every[k]) * time.Second
		prev := from
		ts := append(append([]time.Time(nil), checks[k]...), now)
		sort.Slice(ts, func(i, j int) bool { return ts[i].Before(ts[j]) })
		for i, t := range ts {
			if t.Before(from) {
				prev = from
				continue
			}
			if ev > 0 && t.Sub(prev) > 2*ev+10*time.Minute {
				fmt.Fprintf(&b, `<rect x="%.1f" y="4" width="%.1f" height="8" fill="#f99"><title>no report for %s</title></rect>`, sx(prev), sx(t)-sx(prev), agoShort(t.Sub(prev)))
			}
			if i < len(ts)-1 {
				fmt.Fprintf(&b, `<rect x="%.1f" y="1" width="2" height="14" fill="#2a2"><title>%s ago</title></rect>`, sx(t)-1, agoShort(now.Sub(t)))
			}
			prev = t
		}
		b.WriteString(`</svg></td></tr>`)
	}
	b.WriteString(`<tr><td></td><td class="ax"><span>48h ago</span><span>24h ago</span><span>now</span></td></tr></table>`)
	return b.String()
}

func niceMax(v int) int {
	for _, s := range []int{2, 4, 6, 8, 10, 20, 40, 60, 100, 200, 400, 1000, 2000, 5000} {
		if v <= s {
			return s
		}
	}
	return v
}

func (s *Server) renderDash(w http.ResponseWriter, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := s.tmpls["mail.html"].ExecuteTemplate(w, "mail.html", data); err != nil {
		http.Error(w, "the dashboard could not be drawn: "+err.Error(), http.StatusInternalServerError)
	}
}
