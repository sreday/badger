package snort

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"testing"
)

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
