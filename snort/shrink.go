package snort

import (
	"bufio"
	"image"
	"image/draw"
	"io"
	"math"
	"os"
)

// Loading a picture for the headshot work without ever holding it at full
// size as floats (16 bytes a pixel: 75 MB for one 4.7-megapixel creation,
// the memory that froze the server on 2026-12-01).
//
// loadFit gives exactly what fitWithin(toF(decoded), max) gives, value for
// value: the same area filter on premultiplied colour, the same sums in the
// same order. It just does them while the rows come in, so what is held is
// a few rows and the shrunk result (31 MB at 1400 px).

// rowSource hands out a picture row by row as straight 8-bit RGBA.
type rowSource interface {
	size() (w, h int)
	row(dst []uint8) error // the next row, w*4 bytes
}

// imageRows reads rows from a decoded picture, converted the way toF does.
type imageRows struct {
	img  image.Image
	y    int
	line *image.NRGBA
}

func newImageRows(img image.Image) *imageRows {
	return &imageRows{img: img, line: image.NewNRGBA(image.Rect(0, 0, img.Bounds().Dx(), 1))}
}

func (r *imageRows) size() (int, int) { b := r.img.Bounds(); return b.Dx(), b.Dy() }

func (r *imageRows) row(dst []uint8) error {
	b := r.img.Bounds()
	if r.y >= b.Dy() {
		return io.EOF
	}
	draw.Draw(r.line, r.line.Bounds(), r.img, image.Pt(b.Min.X, b.Min.Y+r.y), draw.Src)
	copy(dst, r.line.Pix)
	r.y++
	return nil
}

// fitSize is the size fitWithin shrinks w x h to; ok false when it leaves
// the picture alone.
func fitSize(w, h, max int) (int, int, bool) {
	if w <= max && h <= max {
		return w, h, false
	}
	k := float64(max) / float64(w)
	if h > w {
		k = float64(max) / float64(h)
	}
	return int(float64(w)*k + 0.5), int(float64(h)*k + 0.5), true
}

// span is the source pixels one output pixel averages, with their weights:
// the shrinking branch of resample1D.
type span struct {
	first int
	ws    []float64
	sum   float64
}

func areaSpans(srcN, n int) ([]span, bool) {
	scale := float64(srcN) / float64(n)
	out := make([]span, n)
	for i := 0; i < n; i++ {
		a, b := float64(i)*scale, float64(i+1)*scale
		sp := span{first: -1}
		for s := int(a); s < int(math.Ceil(b)) && s < srcN; s++ {
			w := math.Min(b, float64(s+1)) - math.Max(a, float64(s))
			if w > 0 {
				if sp.first < 0 {
					sp.first = s
				} else if s != sp.first+len(sp.ws) {
					return nil, false
				}
				sp.ws = append(sp.ws, w)
			}
		}
		if sp.first < 0 {
			return nil, false
		}
		for _, w := range sp.ws {
			sp.sum += w
		}
		out[i] = sp
	}
	return out, true
}

// shrinkRows is toF(picture).resize(w, h) for a picture that comes row by
// row and gets smaller on both sides. ok false when it cannot do it the
// same way (then the caller takes the long road).
func shrinkRows(src rowSource, w, h int) (*fimg, bool, error) {
	W, H := src.size()
	if w < 1 || h < 1 || w > W || h > H {
		return nil, false, nil
	}
	hs, ok1 := areaSpans(W, w)
	vs, ok2 := areaSpans(H, h)
	if !ok1 || !ok2 {
		return nil, false, nil
	}
	out := newF(w, h)
	line := make([]uint8, W*4)
	pre := make([]float32, W*4)
	tmp := make([]float32, w*4)
	accs := map[int][]float64{} // the output rows being summed (one or two at a time)
	var spare [][]float64
	lo := 0 // the first output row not finished yet
	for s := 0; s < H; s++ {
		if err := src.row(line); err != nil {
			return nil, true, err
		}
		for i := 0; i < len(line); i += 4 {
			a := float32(line[i+3]) / 255
			pre[i], pre[i+1], pre[i+2], pre[i+3] = float32(line[i])/255*a, float32(line[i+1])/255*a, float32(line[i+2])/255*a, a
		}
		for x := 0; x < w; x++ {
			sp := &hs[x]
			var acc [4]float64
			for k, wt := range sp.ws {
				p := pre[(sp.first+k)*4:]
				for c := 0; c < 4; c++ {
					acc[c] += float64(p[c]) * wt
				}
			}
			q := tmp[x*4:]
			for c := 0; c < 4; c++ {
				q[c] = float32(acc[c] / sp.sum)
			}
		}
		for i := lo; i < h && vs[i].first <= s; i++ {
			sp := &vs[i]
			k := s - sp.first
			if k >= len(sp.ws) {
				continue
			}
			acc := accs[i]
			if acc == nil {
				if n := len(spare); n > 0 {
					acc, spare = spare[n-1], spare[:n-1]
					clear(acc)
				} else {
					acc = make([]float64, w*4)
				}
				accs[i] = acc
			}
			wt := sp.ws[k]
			for j, v := range tmp {
				acc[j] += float64(v) * wt
			}
			if k < len(sp.ws)-1 {
				continue
			}
			q := out.Pix[i*w*4 : (i+1)*w*4]
			for j := range q {
				q[j] = float32(acc[j] / sp.sum)
			}
			for j := 0; j < len(q); j += 4 {
				if a := q[j+3]; a > 1e-6 {
					q[j], q[j+1], q[j+2] = q[j]/a, q[j+1]/a, q[j+2]/a
				} else {
					q[j], q[j+1], q[j+2], q[j+3] = 0, 0, 0, 0
				}
			}
			delete(accs, i)
			spare = append(spare, acc)
			for lo < h && lo <= i && accs[lo] == nil && vs[lo].first+len(vs[lo].ws)-1 <= s {
				lo++
			}
		}
	}
	return out, true, nil
}

// loadFit reads the picture file p as fitWithin(toF(picture), max) would
// give it (max 0: at its own size). Pictures over maxPixels are refused
// from their header, before anything is decoded.
func loadFit(p string, max int) (*fimg, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return nil, errTooBig
	}
	w, h, shrink := fitSize(cfg.Width, cfg.Height, max)
	if max <= 0 {
		shrink = false
	}
	if shrink {
		// A plain PNG is shrunk while it is read.
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		if rows, err := openPNGRows(f); err == nil && rows.w == cfg.Width && rows.h == cfg.Height {
			if out, ok, err := shrinkRows(rows, w, h); ok && err == nil {
				return out, nil
			}
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	if !shrink {
		return toF(img), nil
	}
	// Any other format: decoded once (4 bytes a pixel), then shrunk row by
	// row all the same.
	if out, ok, err := shrinkRows(newImageRows(img), w, h); ok && err == nil {
		return out, nil
	}
	return fitWithin(toF(img), max), nil
}
