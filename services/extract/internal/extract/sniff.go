package extract

import (
	"bytes"
	"unicode/utf8"
)

// Kind is what a file is, told by its first bytes and never by its name or the type it was sent
// as, both of which the sender chose.
type Kind string

// The kinds the service reads.
const (
	PDF     Kind = "pdf"
	Image   Kind = "image"
	DOCX    Kind = "docx"
	Text    Kind = "text"
	Unknown Kind = ""
)

// sniffBytes is how much of a file Sniff needs.
const sniffBytes = 8192

// Sniff tells what head, the start of a file, belongs to. A zip is only a Word file once its
// listing shows the document part, which Sniff cannot see, so it says DOCX for any zip and the
// reader checks.
func Sniff(head []byte) Kind {
	switch {
	case bytes.HasPrefix(head, []byte("%PDF-")):
		return PDF
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")),
		bytes.HasPrefix(head, []byte("\xff\xd8\xff")),
		len(head) >= 12 && bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")),
		bytes.HasPrefix(head, []byte("II*\x00")), bytes.HasPrefix(head, []byte("MM\x00*")):
		return Image
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		return DOCX
	case plainText(head):
		return Text
	}
	return Unknown
}

// plainText is true for UTF-8 with no NUL and few control characters. head may end inside a
// character, so up to three bytes at its end are let go.
func plainText(head []byte) bool {
	if len(head) == 0 || bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	head = bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))
	valid := false
	for cut := 0; cut <= 3 && cut <= len(head) && !valid; cut++ {
		if utf8.Valid(head[:len(head)-cut]) {
			head, valid = head[:len(head)-cut], true
		}
	}
	if !valid {
		return false
	}
	control := 0
	for _, b := range head {
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' && b != '\f' {
			control++
		}
	}
	return control*100 <= len(head)
}
