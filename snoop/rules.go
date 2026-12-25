package snoop

import (
	"fmt"
	"net/url"
)

// RulesFile is the talk-scoring rules on Mark's Drive, a plain text file.
const RulesFile = "Snort scoring rules.txt"

// ScoringRules reads that file, for Snort. Only a file Mark's own account
// holds counts: one shared by somebody else under the same name does not.
// Nothing is kept on the server.
func (s *Server) ScoringRules() (string, error) {
	if r := s.RawReady(); r != "" {
		return "", fmt.Errorf("%s", r)
	}
	var a struct {
		Files []driveFile `json:"files"`
	}
	q := url.Values{"q": {"name = '" + RulesFile + "' and 'me' in owners and trashed = false"}, "fields": {"files(id,name)"}, "pageSize": {"5"}}
	if err := s.google.getJSON(driveAPI+"/files?"+q.Encode(), &a); err != nil {
		return "", err
	}
	if len(a.Files) != 1 {
		return "", fmt.Errorf("%d files named %s", len(a.Files), RulesFile)
	}
	data, err := s.google.do("GET", driveAPI+"/files/"+url.PathEscape(a.Files[0].ID)+"?alt=media", "", nil)
	return string(data), err
}
