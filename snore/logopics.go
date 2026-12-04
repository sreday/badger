package snore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/sreday/badger/pkg/picjob"
	"github.com/sreday/badger/web"
)

// Logos come from other people's websites, at any size. The server works on
// a small one itself; a large one goes to the picture worker (pkg/picjob),
// a short-lived child with its own memory cap, so a huge picture can never
// use the server's memory (postmortem 2026-12-01: the logo code decoded
// whatever it was sent, and only then looked at the size). The size is read
// from the header before anything is decoded.
//
// A logo the worker fails on is written down (pictures/marks.json): it gets
// one more try after a wait, then it is left alone.

// smallLogo: up to this many pixels the server decodes a logo itself
// (8 MB decoded). Nearly every logo is far smaller.
const smallLogo = 2_000_000

const (
	logoSmall = iota
	logoLarge
	logoTooBig
)

// logoSize sorts a picture by the size in its header: small (the server
// works on it), large (the worker does), or over limit pixels (nobody
// does). A header that cannot be read counts as small: the decoder then
// refuses it as before.
func logoSize(data []byte, limit int) int {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return logoSmall
	}
	px := cfg.Width * cfg.Height
	switch {
	case cfg.Width <= 0 || cfg.Height <= 0 || px > limit:
		return logoTooBig
	case px > smallLogo:
		return logoLarge
	}
	return logoSmall
}

var (
	logoPicsMu sync.Mutex
	logoPics   *picjob.Runner
)

// logoPictures says where the worker's jobs and marks live; the first call
// counts.
func logoPictures(dir string) {
	logoPicsMu.Lock()
	defer logoPicsMu.Unlock()
	if logoPics == nil {
		logoPics = &picjob.Runner{Dir: dir, Stop: web.Context().Done()}
	}
}

type logoArgs struct {
	Fn  string `json:"fn"` // light, ink, cut or trim
	In  string `json:"in"`
	Out string `json:"out"`
}

type logoOut struct {
	OK    bool `json:"ok"`    // a new picture was written to Out
	Light bool `json:"light"` // fn light: the picture is white or close to it
}

func init() {
	picjob.Register("snore.logo", func(raw json.RawMessage) (any, error) {
		var a logoArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(a.In)
		if err != nil {
			return nil, err
		}
		var out logoOut
		var made []byte
		switch a.Fn {
		case "light":
			out.Light = lightPNGHere(data)
		case "ink":
			made, _, out.OK = inkDarkHere(data)
		case "cut":
			made, out.OK = cutWhiteHere(data)
		case "trim":
			made, out.OK = trimEdgesHere(data)
		default:
			return nil, errors.New("unknown logo work")
		}
		if out.OK {
			if err := os.WriteFile(a.Out, made, 0o600); err != nil {
				return nil, err
			}
		}
		return out, nil
	})
}

// logoInWorker does fn on a large logo in the picture worker. A worker that
// fails means "no": the logo stays as it was.
func logoInWorker(fn string, data []byte) (made []byte, ok, light bool) {
	logoPicsMu.Lock()
	r := logoPics
	logoPicsMu.Unlock()
	if r == nil {
		return nil, false, false
	}
	sum := sha256.Sum256(data)
	key := fn + "-" + hex.EncodeToString(sum[:8])
	dir := filepath.Join(r.Dir, "tmp")
	if os.MkdirAll(dir, 0o700) != nil {
		return nil, false, false
	}
	a := logoArgs{Fn: fn, In: filepath.Join(dir, key+".in"), Out: filepath.Join(dir, key+".out")}
	if os.WriteFile(a.In, data, 0o600) != nil {
		return nil, false, false
	}
	defer os.Remove(a.In)
	defer os.Remove(a.Out)
	var out logoOut
	if err := r.Run(key, "snore.logo", a, &out); err != nil {
		if !errors.Is(err, picjob.ErrBlocked) && !errors.Is(err, picjob.ErrStopped) {
			log.Printf("Snore: a large logo was left as it is: %v", err)
		}
		return nil, false, false
	}
	if out.OK {
		if made, err := os.ReadFile(a.Out); err == nil {
			return made, true, out.Light
		}
		return nil, false, false
	}
	return nil, false, out.Light
}
