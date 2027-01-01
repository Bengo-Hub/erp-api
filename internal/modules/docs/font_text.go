package docs

import (
	"strings"
	"unicode"

	"github.com/go-pdf/fpdf"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/unicode/norm"
)

// fontText translates text into the one-byte encoding of the PDF's built-in fonts (cp1252), which knows
// é and dashes but not every letter: "Ngũgĩ" is printed as "Ngugi", where fpdf alone prints "Ng.g.".
// Bytes that are no valid UTF-8 are dropped, because fpdf panics on them when it splits lines.
func fontText(pdf *fpdf.Fpdf) func(string) string {
	base := pdf.UnicodeTranslatorFromDescriptor("")
	return func(s string) string { return base(plainLetters(strings.ToValidUTF8(s, ""))) }
}

// plainLetters takes the accents off the letters that cp1252 lacks.
func plainLetters(s string) string {
	return strings.Map(func(r rune) rune {
		if _, ok := charmap.Windows1252.EncodeRune(r); ok {
			return r
		}
		for _, part := range norm.NFD.String(string(r)) {
			if _, ok := charmap.Windows1252.EncodeRune(part); ok {
				return part
			}
		}
		if unicode.Is(unicode.Mn, r) {
			return -1 // an accent without a letter
		}
		return r
	}, norm.NFC.String(s))
}
