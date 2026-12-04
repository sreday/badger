package snort

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// noisePicture: an invented picture with smooth areas, noise and every
// kind of alpha, so each PNG row filter and each weight gets used.
func noisePicture(w, h int, seed int64) *image.NRGBA {
	rnd := rand.New(rand.NewSource(seed))
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := img.PixOffset(x, y)
			v := uint8((x*7 + y*3) / 5)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2] = v, uint8(y/3), uint8(x/2)
			switch {
			case (x/97+y/61)%3 == 0:
				img.Pix[i+3] = 0
			case (x/97+y/61)%3 == 1:
				img.Pix[i+3] = 255
			default:
				img.Pix[i+3] = uint8(rnd.Intn(256))
				img.Pix[i] = uint8(rnd.Intn(256))
			}
		}
	}
	return img
}

func sameF(a, b *fimg) bool {
	if a.W != b.W || a.H != b.H || len(a.Pix) != len(b.Pix) {
		return false
	}
	for i := range a.Pix {
		if math.Float32bits(a.Pix[i]) != math.Float32bits(b.Pix[i]) {
			return false
		}
	}
	return true
}

// The row-by-row loader gives, value for value, what decoding the whole
// picture, turning it into floats and shrinking it gave before.
func TestLoadFitIsTheOldShrinkBitForBit(t *testing.T) {
	dir := t.TempDir()
	type tc struct {
		name string
		data []byte
	}
	enc := func(img image.Image, lvl png.CompressionLevel) []byte {
		var b bytes.Buffer
		(&png.Encoder{CompressionLevel: lvl}).Encode(&b, img)
		return b.Bytes()
	}
	big := noisePicture(1477, 1901, 1)
	opaque := image.NewRGBA(big.Bounds())
	for i := 0; i < len(big.Pix); i += 4 {
		opaque.Pix[i], opaque.Pix[i+1], opaque.Pix[i+2], opaque.Pix[i+3] = big.Pix[i], big.Pix[i+1], big.Pix[i+2], 255
	}
	deep := image.NewNRGBA64(image.Rect(0, 0, 1500, 300))
	grey := image.NewGray(image.Rect(0, 0, 1450, 800))
	for y := 0; y < 300; y++ {
		for x := 0; x < 1500; x++ {
			deep.SetNRGBA64(x, y, color.NRGBA64{uint16(x * 40), uint16(y * 200), uint16(x * y), uint16(x * 43)})
		}
	}
	for i := range grey.Pix {
		grey.Pix[i] = uint8(i * 7)
	}
	var jpg bytes.Buffer
	jpeg.Encode(&jpg, opaque, &jpeg.Options{Quality: 80})
	cases := []tc{
		{"rgba", enc(big, png.DefaultCompression)},
		{"rgba best", enc(noisePicture(1500, 260, 7), png.BestCompression)},
		{"rgba stored", enc(noisePicture(260, 1500, 8), png.NoCompression)},
		{"rgb", enc(opaque, png.DefaultCompression)},
		{"wide", enc(noisePicture(3000, 40, 2), png.DefaultCompression)},
		{"tall", enc(noisePicture(3, 1500, 3), png.DefaultCompression)},
		{"just over", enc(noisePicture(1401, 1400, 4), png.DefaultCompression)},
		{"small", enc(noisePicture(900, 1200, 5), png.DefaultCompression)},
		{"16 bit", enc(deep, png.DefaultCompression)},
		{"grey", enc(grey, png.DefaultCompression)},
		{"jpeg", jpg.Bytes()},
	}
	for _, c := range cases {
		img, err := decodeImage(c.data)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		want := fitWithin(toF(img), cutMaxSide)
		p := filepath.Join(dir, "in")
		os.WriteFile(p, c.data, 0o600)
		got, err := loadFit(p, cutMaxSide)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !sameF(got, want) {
			t.Errorf("%s: the row-by-row shrink differs from the old one (%dx%d vs %dx%d)", c.name, got.W, got.H, want.W, want.H)
		}
		full, err := loadFit(p, 0)
		if err != nil || !sameF(full, toF(img)) {
			t.Errorf("%s: at full size it differs from toF", c.name)
		}
	}
	// The plain PNGs really went row by row (no full decode behind it).
	for _, c := range cases[:5] {
		rows, err := openPNGRows(bytes.NewReader(c.data))
		if err != nil {
			t.Errorf("%s: not read row by row: %v", c.name, err)
			continue
		}
		w, h := rows.size()
		line := make([]uint8, w*4)
		for y := 0; y < h; y++ {
			if err := rows.row(line); err != nil {
				t.Errorf("%s: row %d: %v", c.name, y, err)
				break
			}
		}
	}
}

// A damaged or odd PNG is left to the standard decoder, so it is read (or
// refused) exactly as before.
func TestPNGRowsLeaveOddFilesAlone(t *testing.T) {
	var b bytes.Buffer
	png.Encode(&b, noisePicture(1600, 50, 6))
	data := b.Bytes()
	cut := data[:len(data)-30]
	if rows, err := openPNGRows(bytes.NewReader(cut)); err == nil {
		line := make([]uint8, 1600*4)
		for y := 0; y < 50 && err == nil; y++ {
			err = rows.row(line)
		}
		if err == nil {
			t.Error("a cut-off PNG was read row by row without complaint")
		}
	}
	flip := append([]byte(nil), data...)
	flip[len(flip)/2] ^= 0x55
	p := filepath.Join(t.TempDir(), "in")
	os.WriteFile(p, flip, 0o600)
	_, errOld := decodeImage(flip)
	_, errNew := loadFit(p, cutMaxSide)
	if (errOld == nil) != (errNew == nil) {
		t.Errorf("a damaged PNG: before %v, now %v", errOld, errNew)
	}
	var pal bytes.Buffer
	png.Encode(&pal, image.NewPaletted(image.Rect(0, 0, 20, 20), color.Palette{color.Black, color.White}))
	if _, err := openPNGRows(bytes.NewReader(pal.Bytes())); err == nil {
		t.Error("a palette PNG was taken as plain")
	}
}
