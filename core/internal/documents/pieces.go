package documents

import (
	"strings"
	"unicode/utf8"
)

// Sizes of a piece, in characters: pieces are made near pieceChars, never past maxPiece.
const (
	pieceChars = 1200
	maxPiece   = 2000
)

// Pieces cuts text into pieces of a few paragraphs, at blank lines where it can, then at line
// ends, then at spaces, and only as a last resort inside a word. Every character of text is in
// exactly one piece, apart from the breaks the cuts fall on.
func Pieces(text string) []string {
	text = strings.TrimSpace(text)
	var out []string
	for text != "" {
		if utf8.RuneCountInString(text) <= maxPiece {
			out = append(out, text)
			break
		}
		cut := cutAt(text)
		piece := strings.TrimSpace(text[:cut])
		if piece != "" {
			out = append(out, piece)
		}
		text = strings.TrimSpace(text[cut:])
	}
	return out
}

var breaks = []string{"\n\n", "\n", ". ", " "}

// cutAt is where the first piece of text ends, in bytes: the best break at or before pieceChars
// characters but not before half of that, else the first break after pieceChars, else maxPiece.
func cutAt(text string) int {
	low, target, limit := byteAt(text, pieceChars/2), byteAt(text, pieceChars), byteAt(text, maxPiece)
	for _, sep := range breaks {
		if i := strings.LastIndex(text[:target], sep); i >= low {
			return i + len(sep)
		}
	}
	for _, sep := range breaks {
		if i := strings.Index(text[target:limit], sep); i >= 0 {
			return target + i + len(sep)
		}
	}
	return limit
}

// byteAt is the byte offset of the n-th character of s, or len(s).
func byteAt(s string, n int) int {
	for i := range s {
		if n == 0 {
			return i
		}
		n--
	}
	return len(s)
}
