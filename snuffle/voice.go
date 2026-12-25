package snuffle

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The voice. The phone holds a base of ready phrases (voice/f.json and
// m.json) and keeps every new one it hears, so most answers start at once.
// A new phrase goes from the phone straight to ElevenLabs over a line this
// server only hands out a one-time pass for: one hop less to wait for, the
// words never come here, and the key never leaves here.

const (
	elevenLabs = "https://api.elevenlabs.io"
	earModel   = "scribe_v2_realtime"
	voiceModel = "eleven_flash_v2_5" // the fastest one
)

var voices = map[string]string{"f": "7xkIw9qTVhRVsWS0qLWu", "m": "AIJ0ViCZ83NSXLNIERjD"}

// voiceKey is read each time: tools/snuffle-voice-key.sh puts it in place without a restart.
func (s *Server) voiceKey() string {
	b, _ := os.ReadFile(filepath.Join(s.cfg.DataDir, "snuffle", "voice.key"))
	return strings.TrimSpace(string(b))
}

// isOpen: the request comes from a phone that is let in and open now.
func (s *Server) isOpen(r *http.Request) bool {
	c, err := r.Cookie(cookie)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q := &request{now: s.cfg.Now()}
	s.know(q, c.Value)
	return q.known() == nil && q.open.unlocked(q.now)
}

// voicePass gives an open phone one pass: for one phrase to say, or ({"hear":true}) for one press of the button to be written down.
func (s *Server) voicePass(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	fail := func(status int, msg string) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(refusal{Msg: msg})
	}
	if !s.isOpen(r) {
		fail(http.StatusForbidden, "Open Snuffle first.")
		return
	}
	// Outside the lock: nobody waits for ElevenLabs.
	var in struct{ Hear bool }
	json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&in)
	kind := "tts_websocket"
	if in.Hear {
		kind = "realtime_scribe"
	}
	key := s.voiceKey()
	if key == "" {
		fail(http.StatusServiceUnavailable, "No voice key on the server yet.")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, s.cfg.VoiceURL+"/v1/single-use-token/"+kind, nil)
	if err != nil {
		fail(http.StatusInternalServerError, "The voice is not reachable.")
		return
	}
	req.Header.Set("xi-api-key", key)
	res, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		log.Printf("snuffle: the voice service does not answer")
		fail(http.StatusBadGateway, "The voice is not reachable.")
		return
	}
	defer res.Body.Close()
	var pass struct {
		Token string `json:"token"`
	}
	if b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10)); res.StatusCode != http.StatusOK || json.Unmarshal(b, &pass) != nil || pass.Token == "" {
		log.Printf("snuffle: the voice service said %d", res.StatusCode)
		fail(http.StatusBadGateway, "The voice is not reachable.")
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"pass": pass.Token, "url": voiceSocket(s.cfg.VoiceURL), "model": voiceModel, "ear": earModel, "voices": voices})
}

func voiceSocket(u string) string { return "ws" + strings.TrimPrefix(u, "http") }
