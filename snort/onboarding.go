package snort

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

// Onboarding goes through the sites' own onboarding form backend (the
// Apps Script behind /<event>/onboarding/, llmday/_build/onboarding-form.gs),
// exactly as the page does: the event's facts come from the page itself,
// the passphrase from SNORT_ONBOARDING ("sreday=<pass>,llmday=<pass>,...").
// Snort always schedules: the script leaves a Gmail draft, and deleting the
// draft cancels the send.
//
// Snort is the only sender (speakers.go, stepSent): at the due time its own
// loop sends the waiting draft through Snap and writes the sent message's
// id on the card. The form's own timer is not relied on (2026-12-03: it did
// not run and the mail went out 3.5 hours late); should it still fire, it
// finds the draft gone, as Snort does when the timer was first: a draft goes
// out once.

const onboardingDelay = 60 * time.Minute

// onboardingSubject is in the subject of every onboarding draft.
const onboardingSubject = "Info for speakers"

var (
	obURLRe   = regexp.MustCompile(`var OB_URL\s*=\s*"([^"]*)"`)
	obEventRe = regexp.MustCompile(`(?s)var OB_EVENT\s*=\s*(\{.*?\});\s*\n`)
)

func onboardingPass(brand string) string {
	for _, kv := range strings.Split(os.Getenv("SNORT_ONBOARDING"), ",") {
		if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok && strings.EqualFold(strings.TrimSpace(k), brand) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

var onboardingClient = &http.Client{Timeout: 60 * time.Second}

// readOnboardingPage returns the form's address and the event's facts, as
// the event's /onboarding/ page carries them.
func readOnboardingPage(pageURL string) (string, json.RawMessage, error) {
	resp, err := onboardingClient.Get(pageURL)
	if err != nil {
		return "", nil, fmt.Errorf("The event's onboarding page did not answer.")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("The event has no onboarding page.")
	}
	u := obURLRe.FindSubmatch(body)
	e := obEventRe.FindSubmatch(body)
	if u == nil || e == nil || len(u[1]) == 0 {
		return "", nil, fmt.Errorf("The onboarding page has no form set up.")
	}
	if !json.Valid(e[1]) {
		return "", nil, fmt.Errorf("The onboarding page's event facts could not be read.")
	}
	return string(u[1]), json.RawMessage(e[1]), nil
}

func (s *Server) scheduleOnboarding(ev Event, emails []string) error {
	pass := onboardingPass(ev.Brand)
	if pass == "" {
		return fmt.Errorf("Snort has no onboarding passphrase for %s yet.", brandNames[ev.Brand])
	}
	page := strings.TrimSuffix(ev.URL, "/") + "/onboarding/"
	formURL, facts, err := readOnboardingPage(page)
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{
		"action": "schedule", "delay_minutes": int(onboardingDelay / time.Minute),
		"pass": pass, "brand": ev.Brand, "emails": emails, "event": facts,
	})
	resp, err := onboardingClient.Post(formURL, "text/plain;charset=utf-8", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("The onboarding form did not answer.")
	}
	defer resp.Body.Close()
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
	if !out.OK {
		switch out.Error {
		case "unauthorized", "locked":
			return fmt.Errorf("The onboarding form refused Snort's passphrase.")
		case "":
			return fmt.Errorf("The onboarding form gave no answer.")
		}
		return fmt.Errorf("The onboarding form said: %s.", out.Error)
	}
	return nil
}
