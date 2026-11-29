package snitch

import (
	"bytes"
	"fmt"
	"strings"

	"golang.org/x/text/encoding/charmap"
)

// A small text-only PDF writer for the weekly review: A4 pages, the
// built-in Helvetica, headings and wrapped paragraphs. No library needed.

type pdfLine struct {
	Text  string
	Style int  // 0 body, 1 title, 2 heading, 3 small grey
	Break bool // a new page before this line
}

const (
	pdfW, pdfH   = 595.0, 842.0
	pdfMargin    = 56.0
	pdfTextWidth = pdfW - 2*pdfMargin
)

// pdfStyle: font (1 = Helvetica, 2 = Helvetica-Bold), size, leading, space above, grey.
func pdfStyle(style int) (font int, size, lead, above, grey float64) {
	switch style {
	case 1:
		return 2, 20, 26, 0, 0
	case 2:
		return 2, 12.5, 17, 14, 0
	case 3:
		return 1, 9, 12, 2, .45
	}
	return 1, 10.5, 15, 3, 0
}

// pdfWrap breaks text to the page width. Helvetica's letters average about
// half the font size; that is close enough for ragged-right text.
func pdfWrap(text string, size float64, bold bool) []string {
	per := .5
	if bold {
		per = .56
	}
	limit := int(pdfTextWidth / (size * per))
	var out []string
	line := ""
	for _, w := range strings.Fields(text) {
		for len(w) > limit { // a long link
			if line != "" {
				out, line = append(out, line), ""
			}
			out, w = append(out, w[:limit]), w[limit:]
		}
		if line != "" && len(line)+1+len(w) > limit {
			out, line = append(out, line), ""
		}
		if line != "" {
			line += " "
		}
		line += w
	}
	if line != "" || len(out) == 0 {
		out = append(out, line)
	}
	return out
}

func pdfEscape(s string) string {
	s = strings.NewReplacer("‘", "'", "’", "'", "“", "\"", "”", "\"", "–", "-", "—", "-", "…", "...").Replace(s)
	enc := charmap.Windows1252.NewEncoder()
	var b strings.Builder
	for _, r := range s {
		c, err := enc.String(string(r))
		if err != nil || len(c) != 1 {
			c = "?"
		}
		switch c[0] {
		case '(', ')', '\\':
			b.WriteByte('\\')
			b.WriteByte(c[0])
		default:
			if c[0] < 32 || c[0] > 126 {
				fmt.Fprintf(&b, "\\%03o", c[0])
			} else {
				b.WriteByte(c[0])
			}
		}
	}
	return b.String()
}

func textPDF(lines []pdfLine) []byte {
	var pages []string
	var cur strings.Builder
	y := pdfH - pdfMargin
	flush := func() {
		pages = append(pages, cur.String())
		cur.Reset()
		y = pdfH - pdfMargin
	}
	for _, l := range lines {
		if l.Break && cur.Len() > 0 {
			flush()
		}
		font, size, lead, above, grey := pdfStyle(l.Style)
		rows := pdfWrap(l.Text, size, font == 2)
		if y-above-lead*float64(len(rows)) < pdfMargin && cur.Len() > 0 && len(rows) < 12 {
			flush()
		}
		if cur.Len() > 0 {
			y -= above
		}
		for _, row := range rows {
			if y-lead < pdfMargin {
				flush()
			}
			y -= lead
			fmt.Fprintf(&cur, "BT /F%d %.1f Tf %.2f g %.1f %.1f Td (%s) Tj ET\n", font, size, grey, pdfMargin, y, pdfEscape(row))
		}
	}
	if cur.Len() > 0 || len(pages) == 0 {
		flush()
	}

	var buf bytes.Buffer
	var offs []int
	obj := func(body string) {
		offs = append(offs, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", len(offs), body)
	}
	buf.WriteString("%PDF-1.4\n")
	// 1 catalog, 2 pages, 3 and 4 fonts, then a page and its content each.
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 5+2*i)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)))
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold /Encoding /WinAnsiEncoding >>")
	for i, p := range pages {
		obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.0f %.0f] /Resources << /Font << /F1 3 0 R /F2 4 0 R >> >> /Contents %d 0 R >>", pdfW, pdfH, 6+2*i))
		obj(fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(p), p))
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&buf, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, xref)
	return buf.Bytes()
}
