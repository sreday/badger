package snuffle

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	vw "github.com/descope/virtualwebauthn"
)

type rig struct {
	t   *testing.T
	dir string
	now time.Time
	s   *Server
	ts  *httptest.Server
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, dir: t.TempDir(), now: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
	r.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		http.StripPrefix("/snuffle", r.s.Handler()).ServeHTTP(w, q)
	}))
	t.Cleanup(r.ts.Close)
	r.restart()
	return r
}

func (r *rig) restart() {
	r.t.Helper()
	s, err := New(Config{Base: "/snuffle", DataDir: r.dir, PublicURL: "https://badger.example", Now: func() time.Time { return r.now }})
	if err != nil {
		r.t.Fatal(err)
	}
	r.s = s
}

func (r *rig) code(user, code string, good time.Duration) {
	b, _ := json.Marshal(setupCode{hashOf(cleanCode(code)), r.now.Add(good)})
	if err := os.WriteFile(filepath.Join(r.dir, "snuffle", "setup-"+user+".json"), b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// ph is a browser: its cookie and its passkeys.
type ph struct {
	*rig
	cookie string
	auth   vw.Authenticator
	origin string
}

func (r *rig) phone() *ph {
	return &ph{rig: r, auth: vw.NewAuthenticatorWithOptions(vw.AuthenticatorOptions{}), origin: "https://badger.example"}
}

func (p *ph) raw(method, path, body string, head ...string) (int, []byte) {
	p.t.Helper()
	q, _ := http.NewRequest(method, p.ts.URL+"/snuffle/"+path, strings.NewReader(body))
	q.Header.Set("User-Agent", "iPhone")
	if p.cookie != "" {
		q.Header.Set("Cookie", cookie+"="+p.cookie)
	}
	for i := 0; i+1 < len(head); i += 2 {
		q.Header.Set(head[i], head[i+1])
	}
	a, err := http.DefaultClient.Do(q)
	if err != nil {
		p.t.Fatal(err)
	}
	defer a.Body.Close()
	for _, c := range a.Cookies() {
		if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/snuffle/" {
			p.t.Errorf("loose cookie: %v", c)
		}
		p.cookie = c.Value
	}
	b, _ := io.ReadAll(a.Body)
	return a.StatusCode, b
}

func (p *ph) post(want int, path, body string) stateView {
	p.t.Helper()
	code, b := p.raw("POST", "api/"+path, body)
	if code != want {
		p.t.Fatalf("%s: %d %s, want %d", path, code, b, want)
	}
	var v stateView
	json.Unmarshal(b, &v)
	return v
}

func (p *ph) step(want string) stateView {
	p.t.Helper()
	_, b := p.raw("GET", "api/state", "")
	var v stateView
	json.Unmarshal(b, &v)
	if v.Step != want {
		p.t.Fatalf("step %q, want %q", v.Step, want)
	}
	return v
}

func (p *ph) rp() vw.RelyingParty {
	return vw.RelyingParty{Name: "Snuffle", ID: "badger.example", Origin: p.origin}
}

func (p *ph) addAnswer() string {
	p.t.Helper()
	_, b := p.raw("POST", "api/face/add", "{}")
	o, err := vw.ParseAttestationOptions(string(b))
	if err != nil {
		p.t.Fatalf("%v: %s", err, b)
	}
	c := vw.NewCredential(vw.KeyTypeEC2)
	a := vw.CreateAttestationResponse(p.rp(), p.auth, c, *o)
	p.auth.AddCredential(c)
	return a
}

func (p *ph) faceAnswer() string {
	p.t.Helper()
	_, b := p.raw("POST", "api/face", "{}")
	o, err := vw.ParseAssertionOptions(string(b))
	if err != nil {
		p.t.Fatalf("%v: %s", err, b)
	}
	return vw.CreateAssertionResponse(p.rp(), p.auth, p.auth.Credentials[0], *o)
}

// in lets a phone in with a code from the computer and turns Face ID on.
func (r *rig) in(user, code string) *ph {
	r.t.Helper()
	p := r.phone()
	r.code(user, code, time.Hour)
	p.post(200, "setup", `{"code":"`+code+`"}`)
	p.step("face")
	p.post(200, "face/add/done", p.addAnswer())
	return p
}

func (r *rig) boss() *ph { return r.in("Ultra", "abcd efgh-jkmn-pqrs-tuvw") }

func TestSetupCode(t *testing.T) {
	r := newRig(t)
	p := r.phone()
	try := func(want int) { t.Helper(); p.post(want, "setup", `{"code":"ABCDEFGH"}`) }
	try(403) // none made
	r.code("Ultra", "ABCDEFGH", -time.Second)
	try(403) // too old
	r.code("Ultra", "ABCDEFGH", time.Hour)
	p.post(403, "setup", `{"code":"ABCDEFGX"}`)
	p.post(403, "setup", `{"code":""}`)
	try(200)
	p.step("face")
	p.post(403, "code", `{"user":"Ultra"}`) // let in, but Face ID is not on: opens nothing
	r.code("Ultra", "ABCDEFGH", time.Hour)  // the file comes back: still used
	x := r.phone()
	x.post(403, "setup", `{"code":"ABCDEFGH"}`)
	x.step("new")
	b, _ := os.ReadFile(filepath.Join(r.dir, "snuffle", "auth.json"))
	if strings.Contains(string(b), p.cookie) || strings.Contains(string(b), "ABCDEFGH") {
		t.Error("a secret is stored as it is")
	}
	if i, _ := os.Stat(filepath.Join(r.dir, "snuffle", "auth.json")); i.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v", i.Mode())
	}

	// Stopped, then tried again, as often as needed, over a restart too.
	for range 30 {
		p.addAnswer()
	}
	p.auth.Credentials = nil
	r.restart()
	p.post(200, "face/add/done", p.addAnswer())
	p.step("in")

	y := r.phone()
	r.code("SREday", "SSSSTTTT", time.Hour)
	y.post(200, "setup", `{"code":"SSSSTTTT"}`)
	r.now = r.now.Add(turnOn)
	y.step("new") // never finished: out after a day
}

func TestFace(t *testing.T) {
	r := newRig(t)
	p := r.boss()
	r.now = r.now.Add(4 * time.Minute)
	p.step("in") // looking keeps it open
	r.now = r.now.Add(away)
	p.step("locked")
	p.post(409, "face/add", "{}") // a cookie alone adds no passkey

	a := p.faceAnswer()
	p.post(200, "face/done", a)
	p.step("in")
	p.post(403, "face/done", a) // the same answer again

	p.auth.Options.UserNotVerified = true // a wrong face, many times: no waiting afterwards
	for range 30 {
		p.post(403, "face/done", p.faceAnswer())
	}
	p.auth.Options.UserNotVerified = false
	p.post(200, "face/done", p.faceAnswer())

	a = p.faceAnswer()
	r.now = r.now.Add(5 * time.Minute)
	p.post(403, "face/done", a) // too late

	p.origin = "https://evil.example"
	p.post(403, "face/done", p.faceAnswer())
	p.origin = "https://badger.example"

	other := r.phone() // another key under the same id
	fake := p.auth.Credentials[0]
	fake.Key = vw.NewCredential(vw.KeyTypeEC2).Key
	other.cookie = p.cookie
	other.auth.AddCredential(fake)
	other.post(403, "face/done", other.faceAnswer())

	a = p.faceAnswer()
	r.restart()
	p.post(403, "face/done", a)
	p.step("locked") // a restart asks again
	p.post(200, "face/done", p.faceAnswer())
	for range 200 { // never put down: still asked again after half a day
		r.now = r.now.Add(4 * time.Minute)
		p.raw("GET", "api/state", "")
	}
	p.step("locked")
}

func (p *ph) makeCode(user string) string {
	p.t.Helper()
	status, b := p.raw("POST", "api/code", `{"user":"`+user+`"}`)
	var v struct{ Code string }
	if json.Unmarshal(b, &v); status != 200 || len(v.Code) != 14 {
		p.t.Fatalf("code: %d %s", status, b)
	}
	return `{"code":"` + v.Code + `"}`
}

func TestPhones(t *testing.T) {
	r := newRig(t)
	p, q := r.boss(), r.phone()
	r.now = r.now.Add(fresh)
	p.post(403, "code", `{"user":"Ultra"}`) // Face ID once more
	p.post(200, "face/done", p.faceAnswer())
	p.post(400, "code", `{"user":"Nobody"}`)
	c := p.makeCode("Ultra")
	r.now = r.now.Add(codeLife)
	q.post(403, "setup", c) // too late
	p.post(200, "face/done", p.faceAnswer())
	c = p.makeCode("Ultra")
	c2 := p.makeCode("Ultra")
	q.post(403, "setup", c) // a new code ends the one before
	q.post(200, "setup", c2)
	q.post(200, "face/add/done", q.addAnswer())
	r.phone().post(403, "setup", c2) // used
	all := q.step("in").Phones
	if len(all) != 2 {
		t.Fatalf("phones %+v", all)
	}

	// Removed: out at once, passkey and all.
	for _, o := range all {
		if o.Here {
			p.post(200, "phones/"+o.ID+"/remove", "{}")
		}
	}
	q.step("new")
	q.post(401, "face", "{}")
	if n := len(r.s.data.Users["Ultra"].Passkeys); n != 1 {
		t.Errorf("%d passkeys left, want 1", n)
	}
	r.restart()
	q.step("new")

	// A passkey that came along through iCloud: works, but only once the phone is let in.
	p.post(200, "face/done", p.faceAnswer())
	q.auth = p.auth
	q.post(200, "setup", p.makeCode("Ultra"))
	q.post(200, "face/done", q.faceAnswer())
	q.step("in")
}

func TestOthersAreNotBoss(t *testing.T) {
	r := newRig(t)
	p, f := r.boss(), r.in("Filmforum", "FFFFGGGG")
	if v := f.step("in"); v.Boss || len(v.Phones) != 1 {
		t.Errorf("Filmforum sees %+v", v)
	}
	f.post(403, "code", `{"user":"Filmforum"}`)
	for _, o := range p.step("in").Phones {
		if o.User == "Ultra" {
			f.post(403, "phones/"+o.ID+"/remove", "{}")
		}
	}
	f.auth = p.auth // Ultra's key does not open a Filmforum phone
	f.post(403, "face/done", f.faceAnswer())
	p.step("in")
}

func TestOnlyOurPagePosts(t *testing.T) {
	r := newRig(t)
	p := r.boss()
	for _, h := range [][]string{{"Origin", "https://evil.example"}, {"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-site"}} {
		if code, _ := p.raw("POST", "api/lock", "{}", h...); code != 403 {
			t.Errorf("%v: %d", h, code)
		}
	}
	p.step("in")
}

func TestPageAndDamage(t *testing.T) {
	r := newRig(t)
	p := r.phone()
	for _, f := range []string{"", "a/app.js", "a/app.css", "a/head.js", "a/voice.js", "a/voice-f.json", "a/voice-m.json", "a/three.module.min.js", "a/app.webmanifest"} {
		if code, b := p.raw("GET", f, ""); code != 200 || len(b) == 0 {
			t.Errorf("%q: %d", f, code)
		}
	}
	if _, b := p.raw("GET", "a/head.js", ""); strings.Contains(string(b), "/*LOGO*/null") || strings.Contains(string(b), "from 'three'") {
		t.Error("the face is not put together")
	}
	os.WriteFile(filepath.Join(r.dir, "snuffle", "auth.json"), []byte("{"), 0o600)
	if _, err := New(Config{DataDir: r.dir}); err == nil {
		t.Error("a damaged file came up as an empty one")
	}
}

func TestVoicePass(t *testing.T) {
	r := newRig(t)
	asked := 0
	eleven := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		asked++
		if q.Header.Get("xi-api-key") != "secret-key" || q.URL.Path != "/v1/single-use-token/tts_websocket" {
			w.WriteHeader(401)
			return
		}
		io.WriteString(w, `{"token":"one-time"}`)
	}))
	defer eleven.Close()
	r.s.cfg.VoiceURL = eleven.URL
	p := r.boss()
	if code, _ := p.raw("POST", "api/voice", "{}"); code != 503 {
		t.Errorf("without a key: %d", code)
	}
	os.WriteFile(filepath.Join(r.dir, "snuffle", "voice.key"), []byte("secret-key\n"), 0o600)
	code, b := p.raw("POST", "api/voice", "{}")
	if code != 200 || !strings.Contains(string(b), "one-time") || strings.Contains(string(b), "secret-key") {
		t.Errorf("%d %s", code, b)
	}
	p.step("in")
	n := asked
	p.post(200, "lock", "{}")
	p.post(403, "voice", "{}")
	r.phone().post(403, "voice", "{}")
	if asked != n {
		t.Error("a closed phone reached the voice service")
	}
}

func TestPhrasesMatch(t *testing.T) {
	var lists [][]string
	b, _ := os.ReadFile("voice/phrases.json")
	if err := json.Unmarshal(b, &lists); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"f", "m"} {
		var pack map[string][]byte
		b, _ := os.ReadFile("voice/" + v + ".json")
		if err := json.Unmarshal(b, &pack); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, l := range lists {
			for _, p := range l {
				n++
				if len(pack[p]) < 2000 {
					t.Errorf("%s: no sound for %q", v, p)
				}
			}
		}
		if n != len(pack) {
			t.Errorf("%s: %d phrases, %d sounds", v, n, len(pack))
		}
	}
}
