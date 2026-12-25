package snuffle

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

// Users are the three seats. There are no others.
var Users = []string{"Ultra", "SREday", "Filmforum"}

const boss = "Ultra" // lets phones in and takes them out

type user struct {
	Handle   []byte                `json:"handle"` // the passkey's user id: random, says nothing
	Passkeys []webauthn.Credential `json:"passkeys,omitempty"`
	UsedCode string                `json:"used_code,omitempty"` // the last set-up code's hash: never accepted twice
}

type phone struct {
	ID      string    `json:"id"`
	User    string    `json:"user"`
	Name    string    `json:"name"`
	Token   string    `json:"token"` // sha256 of the cookie
	Added   time.Time `json:"added"`
	Passkey []byte    `json:"passkey,omitempty"` // the passkey it opens with; none: Face ID is not on yet
}

type data struct {
	Users  map[string]*user `json:"users"`
	Phones []*phone         `json:"phones"`
}

// store keeps the sign-in data and hands out set-up codes. A file today;
// behind an interface so that it can move with Badger to a database.
type store interface {
	load() (*data, error)
	save(*data) error
	setup(user string) (setupCode, bool)
	dropSetup(user string)
}

// setupCode is written by tools/snuffle-code.sh: the hash only, never the code.
type setupCode struct {
	Hash    string    `json:"hash"`
	Expires time.Time `json:"expires"`
}

type files struct{ dir string }

func (f files) load() (*data, error) {
	d := &data{Users: map[string]*user{}}
	b, err := os.ReadFile(filepath.Join(f.dir, "auth.json"))
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	// A damaged file stops the start: coming up empty would forget every phone.
	if err := json.Unmarshal(b, d); err != nil {
		return nil, fmt.Errorf("auth.json: %w", err)
	}
	if d.Users == nil {
		d.Users = map[string]*user{}
	}
	return d, nil
}

func (f files) save(d *data) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return writeWhole(f.dir, "auth.json", b)
}

// writeWhole replaces a file in one go: a crash leaves the old one or the new one.
func writeWhole(dir, name string, b []byte) error {
	t, err := os.CreateTemp(dir, name+"-*.tmp") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(t.Name())
	_, err = t.Write(b)
	if err == nil {
		err = t.Sync()
	}
	if cerr := t.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(t.Name(), filepath.Join(dir, name))
}

func (f files) codeFile(user string) string { return filepath.Join(f.dir, "setup-"+user+".json") }

func (f files) setup(user string) (c setupCode, ok bool) {
	b, err := os.ReadFile(f.codeFile(user))
	return c, err == nil && json.Unmarshal(b, &c) == nil && len(c.Hash) == 64
}

func (f files) dropSetup(user string) { os.Remove(f.codeFile(user)) }
