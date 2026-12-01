package snort

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// cfp.ninja confirmations straight from its database (Marek 2026-12-01:
// "move the headshot trigger to a speaker confirming their talk on the
// platform, and have the email as a double-check"). Every minute Snort asks
// cfp.ninja (read-only, the SNORE_CFP_DB login) for talks whose speakers
// confirmed attendance; each becomes a card at once, with the photo from
// the proposal, so its headshot starts within a minute of the click.
//
// The "Confirmed - <Name> - <Event>" mail is the double-check: when it
// arrives, it is matched to the card (same event, same speakers) and only
// gives the card its Gmail thread, for "mark read" at the end. A mail with
// no card (the database could not be read) still makes one, as before; the
// database then finds the card and leaves it alone.

const cfpLookback = 14 * 24 * time.Hour // the first run, and the furthest back ever

type cfpSpeaker struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Bio      string `json:"bio"`
	JobTitle string `json:"job_title"`
	LinkedIn string `json:"linkedin"`
	Company  string `json:"company"`
	Primary  bool   `json:"primary"`
	Photo    string `json:"photo"`
}

type cfpConfirmed struct {
	ID              uint
	Title, Abstract string
	Speakers        []cfpSpeaker
	At              time.Time
	Event           string
}

// cfpConfirmations reads the talks confirmed since a moment.
var cfpConfirmations = func(since time.Time) ([]cfpConfirmed, error) {
	dsn := cfpDB()
	if dsn == "" {
		return nil, fmt.Errorf("no cfp.ninja login")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.Background())
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	rows, err := tx.Query(ctx, `SELECT p.id, p.title, p.abstract, p.speakers, p.attendance_confirmed_at, e.name
		FROM proposals p JOIN events e ON e.id = p.event_id
		WHERE p.deleted_at IS NULL AND p.attendance_confirmed AND p.attendance_confirmed_at > $1
		ORDER BY p.attendance_confirmed_at LIMIT 100`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cfpConfirmed
	for rows.Next() {
		var c cfpConfirmed
		var raw []byte
		if rows.Scan(&c.ID, &c.Title, &c.Abstract, &raw, &c.At, &c.Event) != nil {
			continue
		}
		json.Unmarshal(raw, &c.Speakers)
		out = append(out, c)
	}
	return out, rows.Err()
}

// cfpLog: when the "not readable" line was last logged (at most hourly; a
// restart logs the next failure at once).
type cfpLog struct {
	cfpLogMu   sync.Mutex
	cfpFailLog time.Time
}

// errKind says what kind of failure it was, and nothing else (no host,
// login or query text in the log: the repo and its logs are public).
func errKind(err error) string {
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg):
		return "database error " + pg.Code + ": " + pg.Message // schema wording only, never data
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case strings.Contains(err.Error(), "no cfp.ninja login"):
		return "no login set"
	default:
		return "connect"
	}
}

func cfpTalkID(id uint) string { return fmt.Sprintf("cfp-%d", id) }

// cfpIntake turns new confirmations into cards.
func (s *Server) cfpIntake() {
	s.sp.mu.Lock()
	since := s.sp.st.CFPSince
	s.sp.mu.Unlock()
	if floor := s.now().Add(-cfpLookback); since.Before(floor) {
		since = floor
	}
	list, err := cfpConfirmations(since)
	if err != nil {
		s.cfpLogMu.Lock()
		quiet := !s.cfpFailLog.IsZero() && s.now().Sub(s.cfpFailLog) < time.Hour
		if !quiet {
			s.cfpFailLog = s.now()
		}
		s.cfpLogMu.Unlock()
		if !quiet {
			log.Printf("snort: cfp.ninja: database not readable (%s), the mail still brings confirmations", errKind(err))
		}
		return
	}
	s.sp.mu.Lock()
	s.sp.st.CFPChecked = s.now()
	s.sp.mu.Unlock()
	added := 0
	for _, c := range list {
		id := cfpTalkID(c.ID)
		s.sp.mu.Lock()
		seen := s.sp.st.Seen[id]
		s.sp.mu.Unlock()
		if !seen {
			if t := s.cfpCard(c); t != nil {
				s.sp.mu.Lock()
				if s.sameTalkLocked(t.EventID, t.People) == nil { // the mail was first: leave its card
					s.sp.st.Talks = append(s.sp.st.Talks, t)
					added++
				}
				s.sp.mu.Unlock()
			}
		}
		s.sp.mu.Lock()
		s.sp.st.Seen[id] = true
		if c.At.After(s.sp.st.CFPSince) {
			s.sp.st.CFPSince = c.At
		}
		s.sp.mu.Unlock()
	}
	s.sp.mu.Lock()
	s.saveSpeakersLocked()
	s.sp.mu.Unlock()
	if added > 0 {
		log.Printf("snort: cfp.ninja: %d confirmed", added)
		go s.kickSpeakers()
	}
}

// cfpCard is the card for a confirmation, or nil when it is not ours (an
// unknown, past or Conf42 event) or the speakers are already on the lineup.
func (s *Server) cfpCard(c cfpConfirmed) *talk {
	ev, ok := s.eventByName(c.Event)
	if !ok || ev.Brand == "conf42" || !ev.Upcoming(s.now()) {
		return nil
	}
	var people []person
	for _, sp := range c.Speakers {
		if strings.TrimSpace(sp.Name) == "" {
			continue
		}
		people = append(people, person{Name: strings.TrimSpace(sp.Name), Email: sp.Email, Company: sp.Company, LinkedIn: sp.LinkedIn, Bio: sp.Bio})
	}
	if len(people) == 0 || s.onLineup(ev, people) {
		return nil
	}
	t := &talk{ID: cfpTalkID(c.ID), Source: "cfpninja", EventID: ev.ID, EventName: ev.Name, Brand: ev.Brand,
		Title: c.Title, Abstract: c.Abstract, People: people, At: c.At, State: tWaiting, Updated: s.now(), Auto: true}
	dir := s.talkDir(t.ID)
	os.MkdirAll(dir, 0o700)
	k := 0
	for _, sp := range c.Speakers {
		if strings.TrimSpace(sp.Name) == "" {
			continue
		}
		if data, ok := dataURLBytes(sp.Photo); ok {
			os.WriteFile(filepath.Join(dir, fmt.Sprintf("original-%d", k)), data, 0o600)
			t.People[k].Photo = "cfp.ninja"
		}
		k++
	}
	return t
}

// sameTalkLocked finds a card of the same event with the same speakers
// (names match loosely: a mail's "Ottilie B" is cfp.ninja's "Ottilie
// Brandvold"). The caller holds sp.mu.
func (s *Server) sameTalkLocked(eventID string, people []person) *talk {
	for _, t := range s.sp.st.Talks {
		if t.EventID != eventID || len(t.People) != len(people) { // a skipped card counts too: it never comes back
			continue
		}
		all := true
		for _, p := range people {
			found := false
			for _, q := range t.People {
				if looseSameName(p.Name, q.Name) {
					found = true
					break
				}
			}
			if !found {
				all = false
				break
			}
		}
		if all {
			return t
		}
	}
	return nil
}
