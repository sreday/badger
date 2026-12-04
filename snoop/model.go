package snoop

import (
	"log"
	"strings"
)

// The reads are meant to come from one model; the routine's model is a
// setting in the Claude account, which the server can't see. It can see the
// model id each answer reports, so it compares that with SNOOP_READ_MODEL
// and says so when they differ (2026-12-04: reads had come from another
// model for nine days before anyone noticed).

// readModel is the model id a call's read reported ("" when it reported
// none, or the call is unread). It is kept in the notes' "By".
func (c *Call) readModel() string {
	if c.ClaudeNotes == nil {
		return ""
	}
	m, ok := strings.CutPrefix(c.ClaudeNotes.By, "Claude (")
	if !ok {
		return ""
	}
	return strings.TrimSuffix(m, ")")
}

// modelOK compares a reported model id with the expected one
// (SNOOP_READ_MODEL: a full id or its beginning; empty = no check).
func (s *Server) modelOK(model string) bool {
	want := strings.TrimSpace(s.cfg.ReadModel)
	return want == "" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), strings.ToLower(want))
}

// WrongModel is the pill on a call read by another model than expected:
// "" when the model is the expected one, there is no check, or no read.
func (s *Server) wrongModel(c *Call) string {
	if c.ClaudeRead == "" || c.ClaudeNotes == nil || s.modelOK(c.readModel()) {
		return ""
	}
	if c.readModel() == "" {
		return "read by a model that gave no name, expected " + strings.TrimSpace(s.cfg.ReadModel)
	}
	return "read by " + c.readModel() + ", expected " + strings.TrimSpace(s.cfg.ReadModel)
}

// checkModel logs one line when an answer comes from another model than
// the expected one.
func (s *Server) checkModel(model string, calls int) {
	if !s.modelOK(model) {
		log.Printf("Snoop: %d call(s) answered by model %q, expected %q (SNOOP_READ_MODEL): set the routine's model", calls, truncate(strings.TrimSpace(model), 60), strings.TrimSpace(s.cfg.ReadModel))
	}
}
