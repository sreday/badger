package snore

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"

	"github.com/sreday/badger/pkg/picjob"
)

// The picture worker is this same binary started as a worker.
func TestMain(m *testing.M) {
	picjob.MaybeWorker()
	os.Setenv("BADGER_PICTURE_SCOPE", "off") // plain children: the same on every machine
	os.Exit(m.Run())
}

// bigLogo: an invented logo of 2,000 x 1,200 pixels (above smallLogo): a
// dark ring with a white middle, on a white box.
func bigLogo(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2000, 1200))
	for y := 0; y < 1200; y++ {
		for x := 0; x < 2000; x++ {
			c := color.NRGBA{255, 255, 255, 255}
			if x >= 500 && x < 1500 && y >= 300 && y < 900 && !(x >= 800 && x < 1200 && y >= 500 && y < 700) {
				c = color.NRGBA{20, 40, 90, 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A large logo is worked on in the picture worker, and comes out exactly as
// the in-process code makes it.
func TestLargeLogoGoesThroughTheWorkerAndComesOutTheSame(t *testing.T) {
	logoPicsMu.Lock()
	old := logoPics
	logoPics = &picjob.Runner{Dir: t.TempDir()}
	r := logoPics
	logoPicsMu.Unlock()
	defer func() { logoPicsMu.Lock(); logoPics = old; logoPicsMu.Unlock() }()

	data := bigLogo(t)
	if logoSize(data, 60_000_000) != logoLarge {
		t.Fatal("the test logo is not large")
	}
	cut, ok := cutWhite(data)
	want, okWant := cutWhiteHere(data)
	if !ok || !okWant || !bytes.Equal(cut, want) {
		t.Fatalf("cut: %v %v, same %v", ok, okWant, bytes.Equal(cut, want))
	}
	if r.Runs() != 1 {
		t.Fatalf("the large logo was not worked on in the worker: %d runs", r.Runs())
	}
	if lightPNG(data) != lightPNGHere(data) {
		t.Fatal("light: the worker says otherwise")
	}
	trim, ok := trimEdges(data)
	wantTrim, okWant := trimEdgesHere(data)
	if ok != okWant || !bytes.Equal(trim, wantTrim) {
		t.Fatal("trim: the worker's differs")
	}
	ink, ext, ok := inkDark(data, "png")
	wantInk, wantExt, okWant := inkDarkHere(data)
	if ok != okWant || ext != wantExt || !bytes.Equal(ink, wantInk) {
		t.Fatal("ink: the worker's differs")
	}
	if r.Runs() != 4 {
		t.Fatalf("%d worker runs for four pieces of work", r.Runs())
	}
	// A small logo never leaves the server.
	small := image.NewNRGBA(image.Rect(0, 0, 40, 40))
	var buf bytes.Buffer
	png.Encode(&buf, small)
	lightPNG(buf.Bytes())
	if r.Runs() != 4 {
		t.Fatal("a small logo went to the worker")
	}
}

// A file whose header claims a huge picture is refused before anything is
// decoded, in the server and in the worker.
func TestHugeLogoIsRefusedFromItsHeader(t *testing.T) {
	var small bytes.Buffer
	png.Encode(&small, image.NewNRGBA(image.Rect(0, 0, 8, 8)))
	hdr := append([]byte{}, small.Bytes()...)
	binary.BigEndian.PutUint32(hdr[16:20], 20000)
	binary.BigEndian.PutUint32(hdr[20:24], 20000)
	binary.BigEndian.PutUint32(hdr[29:33], crc32.ChecksumIEEE(hdr[12:29]))
	if logoSize(hdr, 60_000_000) != logoTooBig {
		t.Fatal("a 400-megapixel header was not seen as too big")
	}
	if _, ok := cutWhite(hdr); ok {
		t.Fatal("cut")
	}
	if _, ok := trimEdges(hdr); ok {
		t.Fatal("trim")
	}
	if _, _, ok := inkDark(hdr, "png"); ok {
		t.Fatal("ink")
	}
	if lightPNG(hdr) {
		t.Fatal("light")
	}
}
