package snort

import (
	"bytes"
	"errors"

	"github.com/sreday/badger/bridge"
)

// What Snort offers Snap (bridge.Lineups): Snap fixes a cell in a sheet and
// asks Snort to push that tab. The push is the Push button's own: same
// keys, same checks, same log.

var errNoEvent = errors.New("no such event")

// LineupEvents lists the events on the board.
func (s *Server) LineupEvents() []bridge.LineupEvent {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []bridge.LineupEvent
	for _, b := range brandOrder {
		for _, ev := range s.events[b] {
			out = append(out, bridge.LineupEvent{ID: ev.ID, Brand: ev.Brand, Name: ev.Name, Day: ev.Day, City: ev.City,
				Year: ev.Year, Quarter: ev.Quarter, Tab: ev.Tab, Upcoming: ev.Upcoming(now)})
		}
	}
	return out
}

// LineupSynced: the website has exactly what the sheet's tab holds.
func (s *Server) LineupSynced(id string) (bool, error) {
	ev, ok := s.event(id)
	if !ok {
		return false, errNoEvent
	}
	ev = s.located(ev)
	file, err := s.lineupFor(ev)
	if err != nil {
		return false, err
	}
	old, err := s.gh.raw(ev.Repo, ev.File)
	if err != nil {
		return false, errNoSiteFile
	}
	return bytes.Equal(old, file), nil
}

// PushLineup pushes the event's tab, one push of an event at a time.
func (s *Server) PushLineup(id string) bridge.LineupPush {
	ev, ok := s.event(id)
	if !ok {
		return bridge.LineupPush{Result: "refused", Note: errNoEvent.Error()}
	}
	s.mu.Lock()
	if s.pushing[id] {
		s.mu.Unlock()
		return bridge.LineupPush{Result: "refused", Note: "a push of this event is already running"}
	}
	s.pushing[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pushing, id)
		s.mu.Unlock()
	}()
	a := s.push(ev)
	e := Entry{What: "push", Event: ev.Name, Result: a.Result, Note: a.Note}
	if a.Commit != "" {
		e.Repo, e.Commit = ev.Repo, a.Commit
	}
	s.record(e)
	return bridge.LineupPush{Result: a.Result, Note: a.Note, URL: a.URL}
}
