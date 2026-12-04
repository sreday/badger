package snort

import (
	"bufio"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"hash"
	"hash/crc32"
	"io"
)

// A PNG read row by row, so a large picture never sits decoded in memory:
// the worker shrinks it while it reads (shrink.go). Only the plain kind is
// read this way, which is what the picture model and the cut-out run send:
// 8 bits per channel, RGB or RGBA, not interlaced. Anything else, and any
// file this reader finds fault with, goes through the standard decoder.

var errNotPlainPNG = errors.New("not a plain PNG")

const pngSig = "\x89PNG\r\n\x1a\n"

type pngRows struct {
	w, h, bpp int
	chunks    *pngChunks
	z         io.ReadCloser
	cur, prev []byte
	y         int
}

// pngChunks reads the file's chunks and hands out the picture data (the
// IDAT chunks' contents, joined), checking every chunk's checksum.
type pngChunks struct {
	r    *bufio.Reader
	left uint32 // of the current IDAT chunk
	crc  hash.Hash32
	in   bool // inside an IDAT chunk
	end  bool // a chunk after the picture data was reached
	next [8]byte
}

// head reads the next chunk's length and type.
func (c *pngChunks) head() (n uint32, typ string, err error) {
	if _, err = io.ReadFull(c.r, c.next[:]); err != nil {
		return 0, "", err
	}
	n = binary.BigEndian.Uint32(c.next[:4])
	if n > 1<<31-1 {
		return 0, "", errNotPlainPNG
	}
	c.crc = crc32.NewIEEE()
	c.crc.Write(c.next[4:])
	return n, string(c.next[4:]), nil
}

// tailCRC reads and checks the checksum that ends a chunk.
func (c *pngChunks) tailCRC() error {
	var b [4]byte
	if _, err := io.ReadFull(c.r, b[:]); err != nil {
		return err
	}
	if binary.BigEndian.Uint32(b[:]) != c.crc.Sum32() {
		return errNotPlainPNG
	}
	return nil
}

// skip reads a chunk's contents without keeping them.
func (c *pngChunks) skip(n uint32) error {
	if _, err := io.CopyN(c.crc, c.r, int64(n)); err != nil {
		return err
	}
	return c.tailCRC()
}

func (c *pngChunks) Read(p []byte) (int, error) {
	for c.left == 0 {
		if c.end {
			return 0, io.EOF
		}
		if c.in {
			if err := c.tailCRC(); err != nil {
				return 0, err
			}
			c.in = false
		}
		n, typ, err := c.head()
		if err != nil {
			return 0, err
		}
		if typ != "IDAT" {
			// The picture data is over: notes may follow, then the end chunk.
			c.end = true
			for typ != "IEND" {
				if typ == "IDAT" || typ == "tRNS" || typ == "PLTE" {
					return 0, errNotPlainPNG
				}
				if err := c.skip(n); err != nil {
					return 0, err
				}
				if n, typ, err = c.head(); err != nil {
					return 0, err
				}
			}
			if err := c.skip(n); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		c.left, c.in = n, true
	}
	if uint32(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.crc.Write(p[:n])
	c.left -= uint32(n)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// openPNGRows starts reading a plain PNG; errNotPlainPNG for any other.
func openPNGRows(r io.Reader) (*pngRows, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	sig := make([]byte, len(pngSig))
	if _, err := io.ReadFull(br, sig); err != nil || string(sig) != pngSig {
		return nil, errNotPlainPNG
	}
	c := &pngChunks{r: br}
	n, typ, err := c.head()
	if err != nil || typ != "IHDR" || n != 13 {
		return nil, errNotPlainPNG
	}
	var hdr [13]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return nil, errNotPlainPNG
	}
	c.crc.Write(hdr[:])
	if c.tailCRC() != nil {
		return nil, errNotPlainPNG
	}
	p := &pngRows{w: int(binary.BigEndian.Uint32(hdr[0:4])), h: int(binary.BigEndian.Uint32(hdr[4:8])), chunks: c}
	depth, colour, interlace := hdr[8], hdr[9], hdr[12]
	switch {
	case depth != 8 || interlace != 0 || hdr[10] != 0 || hdr[11] != 0:
		return nil, errNotPlainPNG
	case colour == 2:
		p.bpp = 3
	case colour == 6:
		p.bpp = 4
	default:
		return nil, errNotPlainPNG
	}
	if p.w <= 0 || p.h <= 0 || p.w > 1<<24 || p.h > 1<<24 {
		return nil, errNotPlainPNG
	}
	// On to the picture data. An RGB picture with a see-through colour
	// (tRNS) is not plain.
	for {
		n, typ, err := c.head()
		if err != nil {
			return nil, errNotPlainPNG
		}
		if typ == "IDAT" {
			c.left, c.in = n, true
			break
		}
		if typ == "tRNS" || typ == "IEND" || c.skip(n) != nil {
			return nil, errNotPlainPNG
		}
	}
	z, err := zlib.NewReader(c)
	if err != nil {
		return nil, errNotPlainPNG
	}
	p.z = z
	p.cur, p.prev = make([]byte, 1+p.w*p.bpp), make([]byte, 1+p.w*p.bpp)
	return p, nil
}

func (p *pngRows) size() (int, int) { return p.w, p.h }

// row fills dst (w*4 bytes) with the next row as straight RGBA.
func (p *pngRows) row(dst []uint8) error {
	if p.y >= p.h {
		return io.EOF
	}
	if _, err := io.ReadFull(p.z, p.cur); err != nil {
		return errNotPlainPNG
	}
	cur, prev, bpp := p.cur[1:], p.prev[1:], p.bpp
	switch p.cur[0] {
	case 0:
	case 1:
		for i := bpp; i < len(cur); i++ {
			cur[i] += cur[i-bpp]
		}
	case 2:
		for i := range cur {
			cur[i] += prev[i]
		}
	case 3:
		for i := 0; i < bpp; i++ {
			cur[i] += prev[i] / 2
		}
		for i := bpp; i < len(cur); i++ {
			cur[i] += uint8((int(cur[i-bpp]) + int(prev[i])) / 2)
		}
	case 4:
		for i := range cur {
			var a, c int
			if i >= bpp {
				a, c = int(cur[i-bpp]), int(prev[i-bpp])
			}
			b := int(prev[i])
			pa, pb, pc := abs(b-c), abs(a-c), abs(a+b-2*c)
			switch {
			case pa <= pb && pa <= pc:
				cur[i] += uint8(a)
			case pb <= pc:
				cur[i] += uint8(b)
			default:
				cur[i] += uint8(c)
			}
		}
	default:
		return errNotPlainPNG
	}
	if bpp == 4 {
		copy(dst, cur)
	} else {
		for x, j := 0, 0; x < p.w; x, j = x+1, j+3 {
			dst[x*4], dst[x*4+1], dst[x*4+2], dst[x*4+3] = cur[j], cur[j+1], cur[j+2], 0xff
		}
	}
	p.cur, p.prev = p.prev, p.cur
	p.y++
	if p.y == p.h {
		return p.finish()
	}
	return nil
}

// finish checks what follows the last row: no more picture data, a sound
// zlib stream, and the file's end chunk.
func (p *pngRows) finish() error {
	var one [1]byte
	if n, err := p.z.Read(one[:]); n != 0 || err != io.EOF {
		return errNotPlainPNG
	}
	if p.z.Close() != nil {
		return errNotPlainPNG
	}
	// Picture data the zlib stream did not use, or a missing end chunk.
	if n, err := p.chunks.Read(one[:]); n != 0 || err != io.EOF {
		return errNotPlainPNG
	}
	return nil
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
