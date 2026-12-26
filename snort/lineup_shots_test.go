package snort

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Everybody here is invented, and drawn.

func skyPNG() []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w42, h42))
	for i := range img.Pix {
		img.Pix[i] = []byte{20, 40, 120, 255}[i%4]
	}
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func pool42(t *testing.T, allowed string) (*Server, Event) {
	t.Helper()
	s, gh, ev := lineupServer(t)
	gh.put("conf42/src", "headshot-backgrounds/DevOps.png", skyPNG())
	s.bud = nil
	s.shotBudget()
	old := cfpPhotos
	t.Cleanup(func() { cfpPhotos = old })
	cfpPhotos = func(id uint) ([]cfpSpeaker, error) {
		return []cfpSpeaker{{Name: map[uint]string{1: "Ada Example", 2: "Ben Sample", 3: "Cleo Specimen"}[id], Photo: "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte("a photo"))}}, nil
	}
	if allowed != "" {
		os.WriteFile(filepath.Join(s.dir, "lineup-headshots"), []byte(allowed+"\n"), 0o600)
	}
	s.takeSubmissions(ev, []submissionRow{sub42(1, "Ada Example", "ada@example.com", "One"), sub42(2, "Ben Sample", "ben@example.com", "Two"), sub42(3, "Cleo Specimen", "cleo@example.com", "Three")})
	score42(s, ev, 1, 500)
	score42(s, ev, 2, 900)
	score42(s, ev, 3, 700)
	return s, ev
}

func TestPoolStaysWithinTheAllowance(t *testing.T) {
	s, _ := pool42(t, "")
	if s.fillPool(); len(s.sp.st.Pool) != 0 {
		t.Fatal("edits without an allowance")
	}
	s, ev := pool42(t, "2")
	s.fillPool()
	s.fillPool()
	p := s.sp.st.Pool
	if len(p) != 2 || p[0].ID != poolID(talkKey(ev.ID, 2)) || p[1].ID != poolID(talkKey(ev.ID, 3)) || p[0].Shots[0].State != jobQueued {
		t.Fatalf("pool %+v", p)
	}
	if len(s.sp.st.Talks) != 0 {
		t.Fatal("a lineup headshot is no speaker card")
	}
	// The purge takes the pictures along.
	dir := s.talkDir(p[0].ID)
	if !fileThere(filepath.Join(dir, "original-0")) {
		t.Fatal("no photo saved")
	}
	delete(s.lu.m, ev.ID)
	s.fillPool()
	if _, err := os.Stat(dir); len(s.sp.st.Pool) != 0 || !os.IsNotExist(err) {
		t.Fatal("pictures left after the purge")
	}
}

func TestPoolHeadshotOnTheEventsSky(t *testing.T) {
	s, ev := pool42(t, "1")
	s.fillPool()
	x := s.sp.st.Pool[0]
	person := testPerson(900, 1200)
	writePNG(filepath.Join(s.talkDir(x.ID), "raw-0.png"), person.toNRGBA())
	x.Shots[0] = shotJob{State: "picked", Pick: 0, From: []int{1}, Faces: map[string]faceMark{"1": {X: 0.5, Chin: 0.45}}}
	if f := x.Shots[0].face(); f.Chin != 0.45 {
		t.Fatalf("face %+v", f)
	}
	s.finishPool()
	if !x.HeadReady {
		t.Fatalf("not made: %+v", x)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/lineups/headshot?key="+talkKey(ev.ID, 2), nil)
	req.SetBasicAuth("admin", "pw")
	s.Handler().ServeHTTP(rec, req)
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "image/") {
		t.Fatal("a headshot without the code")
	}
	img, err := readPicture(filepath.Join(s.talkDir(x.ID), head42File))
	if err != nil || img.Bounds().Dx() != w42 || img.Bounds().Dy() != h42 {
		t.Fatalf("%v %v", err, img)
	}
	if c := color.NRGBAModel.Convert(img.At(2, 2)).(color.NRGBA); c.B < 100 || c.R > 40 {
		t.Fatalf("no sky in the corner: %v", c)
	}
	mid := color.NRGBAModel.Convert(img.At(250, 200)).(color.NRGBA)
	if mid.R != mid.G || mid.G != mid.B {
		t.Fatalf("the person is not black and white: %v", mid)
	}
	// The hair starts 13 px under the top.
	top := -1
	for y := 0; y < h42 && top < 0; y++ {
		if c := color.NRGBAModel.Convert(img.At(250, y)).(color.NRGBA); c.R == c.B {
			top = y
		}
	}
	if top < 10 || top > 17 {
		t.Fatalf("hair at y %d", top)
	}
}

func lineupPhotoCase(t *testing.T) {
	s, ev := pool42(t, "")
	send := func(file []byte, unlocked bool) *httptest.ResponseRecorder {
		body, ct := multipartBody(t, map[string]string{"key": talkKey(ev.ID, 1)}, "photo", file)
		return open42(s, "/admin/lineups/photo", body, ct, unlocked)
	}
	if rec := send(skyPNG(), false); rec.Code != 403 {
		t.Fatalf("without the code: %d", rec.Code)
	}
	if rec := send([]byte("hello"), true); rec.Code != 422 {
		t.Fatalf("no photo: %d", rec.Code)
	}
	if rec := send(skyPNG(), true); rec.Code != 200 || len(s.sp.st.Pool) != 1 || s.sp.st.Pool[0].Shots[0].State != jobQueued {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func multipartBody(t *testing.T, fields map[string]string, name string, file []byte) (*bytes.Buffer, string) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	w, _ := mw.CreateFormFile(name, "photo.png")
	w.Write(file)
	mw.Close()
	return &b, mw.FormDataContentType()
}
