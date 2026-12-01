package snort

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"os"
	"testing"
)

// A card whose picture work took the server down twice is parked, not run a
// third time; a job that finishes clears the note.
func TestHeavyParksACardThatCrashedTwice(t *testing.T) {
	s := testServer(t, newFakeGH())
	tk := &talk{ID: "t1", State: tWorking, Step: "headshot"}
	s.sp.st.Talks = append(s.sp.st.Talks, tk)

	ran := 0
	if !s.heavy("t1", func() { ran++ }) || ran != 1 {
		t.Fatal("a first run did not run")
	}
	if _, err := os.Stat(s.heavyFile()); err == nil {
		t.Fatal("a finished job left its note")
	}

	// Two deaths: the note stays behind as if the process died inside fn.
	writeJSON(s.heavyFile(), heavyMark{ID: "t1", Tries: heavyMaxTries})
	if s.heavy("t1", func() { ran++ }) || ran != 1 {
		t.Fatal("a card that crashed twice ran again")
	}
	if tk.State != tNeeds || tk.Step != "headshot" {
		t.Fatalf("not parked: %s %s", tk.State, tk.Step)
	}

	// Another card's note does not stop this one.
	writeJSON(s.heavyFile(), heavyMark{ID: "other", Tries: heavyMaxTries})
	if !s.heavy("t1", func() { ran++ }) || ran != 2 {
		t.Fatal("another card's note blocked this card")
	}
}

func TestDecodeImageRefusesHugePictures(t *testing.T) {
	var small bytes.Buffer
	png.Encode(&small, image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	if _, err := decodeImage(small.Bytes()); err != nil {
		t.Fatalf("small picture refused: %v", err)
	}
	// A PNG header that claims 20000 x 20000 pixels: refused before decoding.
	hdr := append([]byte{}, small.Bytes()[:33]...)
	hdr[16], hdr[17], hdr[18], hdr[19] = 0, 0, 0x4e, 0x20
	hdr[20], hdr[21], hdr[22], hdr[23] = 0, 0, 0x4e, 0x20
	binary.BigEndian.PutUint32(hdr[29:33], crc32.ChecksumIEEE(hdr[12:29]))
	if _, err := decodeImage(hdr); err != errTooBig {
		t.Fatalf("huge picture: %v", err)
	}
}
