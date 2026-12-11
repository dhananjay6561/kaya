// Package extract reads the text in a file: a PDF's own text, or OCR of its pages when it is a
// scan, OCR of a photo, a Word file's words, or plain text. It runs poppler and tesseract on
// files it is given, with limits on pages, pixels, time and output, since every file comes from
// someone else.
package extract

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg" // photos
	"image/png"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	_ "golang.org/x/image/tiff" // scans
	_ "golang.org/x/image/webp" // stickers and some photos
)

// Methods of reading.
const (
	TextLayer = "text_layer"
	OCR       = "ocr"
	Word      = "docx"
	Plain     = "plain"
)

// Errors a file can end in.
var (
	ErrUnsupported = errors.New("not a kind of file that is read")
	ErrUnreadable  = errors.New("the file is damaged or locked")
	ErrTooLarge    = errors.New("the file is too large to read")
)

// Options configure an Extractor. Zero values take the defaults noted.
type Options struct {
	Runner Runner
	// Languages are tesseract's, joined by "+" (eng+hin).
	Languages string
	// MaxPages is how many pages of a PDF's own text are read (50), and OCRPages how many pages of
	// a scan (10).
	MaxPages int
	OCRPages int
	// MaxChars is the most text one file gives (100,000).
	MaxChars int
	// MaxPixels is the largest photo read (16 million; half that for CMYK). A scanned page is drawn for OCR at 300
	// dots an inch, less for a page so big its longer side would pass PageSide pixels (3600), and
	// never more than PageSide either way, whatever size the PDF says its pages are.
	MaxPixels int
	PageSide  int
	// MaxWordXML is the most bytes of a Word file's text part that are read (20 MB).
	MaxWordXML int64
	// TempDir holds the pages drawn for OCR while they are read.
	TempDir string
}

// Result is what one file gave.
type Result struct {
	Kind      Kind
	Method    string
	Pages     int
	PagesRead int
	Text      string
	Truncated bool
}

// Extractor reads files.
type Extractor struct{ o Options }

// New checks the options and returns an Extractor.
func New(o Options) (*Extractor, error) {
	if o.Runner == nil {
		return nil, errors.New("extract needs a runner")
	}
	if o.Languages == "" {
		o.Languages = "eng+hin"
	}
	if !regexp.MustCompile(`^[a-z_]{3,16}(\+[a-z_]{3,16}){0,4}$`).MatchString(o.Languages) {
		return nil, fmt.Errorf("%q is not a list of tesseract languages such as eng+hin", o.Languages)
	}
	if o.MaxPages == 0 {
		o.MaxPages = 50
	}
	if o.OCRPages == 0 {
		o.OCRPages = 10
	}
	if o.MaxChars == 0 {
		o.MaxChars = 100_000
	}
	if o.MaxPixels == 0 {
		o.MaxPixels = 16_000_000
	}
	if o.PageSide == 0 {
		o.PageSide = 3600
	}
	if o.MaxWordXML == 0 {
		o.MaxWordXML = 20 << 20
	}
	if o.TempDir == "" {
		o.TempDir = os.TempDir()
	}
	return &Extractor{o: o}, nil
}

// File reads the file at path.
func (x *Extractor) File(ctx context.Context, path string) (Result, error) {
	f, err := os.Open(path)
	if err != nil {
		return Result{}, err
	}
	head := make([]byte, sniffBytes)
	n, err := io.ReadFull(f, head)
	_ = f.Close()
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return Result{}, err
	}
	var r Result
	switch kind := Sniff(head[:n]); kind {
	case PDF:
		r, err = x.pdf(ctx, path)
	case Image:
		r, err = x.photo(ctx, path)
	case DOCX:
		r, err = x.word(ctx, path)
	case Text:
		r, err = x.plain(path)
	default:
		return Result{}, ErrUnsupported
	}
	if err != nil {
		return Result{}, err
	}
	r.Text, r.Truncated = x.clip(r.Text, r.Truncated)
	return r, nil
}

var (
	pagesRe    = regexp.MustCompile(`(?m)^Pages:\s+(\d+)\s*$`)
	pageSizeRe = regexp.MustCompile(`(?m)^Page\s+(?:\d+\s+)?size:\s+([0-9.]+) x ([0-9.]+) pts`)
)

// maxPDFPages is the most pages a PDF is taken to have, whatever it says.
const maxPDFPages = 100_000

// lastMatch is the last match of re in info. pdfinfo prints the PDF's own metadata, which its
// writer chose and which can hold lines of any kind, before the lines it works out itself, so
// only the last match is pdfinfo's.
func lastMatch(re *regexp.Regexp, info []byte) [][]byte {
	all := re.FindAllSubmatch(info, -1)
	if len(all) == 0 {
		return nil
	}
	return all[len(all)-1]
}

// dpi is how finely a page is drawn for OCR: 300 dots an inch, the usual for OCR, unless the page
// is so big that would pass side pixels. info is pdfinfo's answer for that page alone.
func dpi(info []byte, side int) int {
	m := lastMatch(pageSizeRe, info)
	if m == nil {
		return 200
	}
	w, errW := strconv.ParseFloat(string(m[1]), 64)
	h, errH := strconv.ParseFloat(string(m[2]), 64)
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
		return 200
	}
	return int(max(50, min(300, float64(side)*72/max(w, h))))
}

func (x *Extractor) pdf(ctx context.Context, path string) (Result, error) {
	info, err := x.o.Runner.Run(ctx, "pdfinfo", "--", path)
	if err != nil {
		return Result{}, fault(ctx, err)
	}
	m := lastMatch(pagesRe, info)
	if m == nil {
		return Result{}, ErrUnreadable
	}
	pages, err := strconv.Atoi(string(m[1]))
	if err != nil || pages < 1 {
		return Result{}, ErrUnreadable
	}
	pages = min(pages, maxPDFPages)
	last := min(pages, x.o.MaxPages)
	out, err := x.o.Runner.Run(ctx, "pdftotext", "-layout", "-enc", "UTF-8", "-eol", "unix", "-f", "1", "-l", strconv.Itoa(last), "--", path, "-")
	if err != nil && !errors.Is(err, ErrToolOutput) {
		return Result{}, fault(ctx, err)
	}
	layer := strings.Join(strings.Split(strings.TrimRight(string(out), "\f"), "\f"), "\n\n")
	r := Result{Kind: PDF, Method: TextLayer, Pages: pages, PagesRead: last, Text: tidy(layer), Truncated: errors.Is(err, ErrToolOutput) || last < pages}
	if !sparse(r.Text, last) {
		return r, nil
	}
	scan, read, err := x.scan(ctx, path, min(pages, x.o.OCRPages))
	if err != nil {
		if visible(r.Text) > 0 {
			return r, nil
		}
		return Result{}, err
	}
	if visible(scan) <= visible(r.Text) {
		return r, nil
	}
	return Result{Kind: PDF, Method: OCR, Pages: pages, PagesRead: read, Text: scan, Truncated: read < pages}, nil
}

// scan reads the first pages of a PDF by drawing each one and reading the picture. A page that
// runs out of time ends the reading, and the pages read so far are kept.
func (x *Extractor) scan(ctx context.Context, path string, pages int) (string, int, error) {
	dir, err := os.MkdirTemp(x.o.TempDir, "pages-")
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	var texts []string
	read := 0
	for page := 1; page <= pages; page++ {
		base := filepath.Join(dir, "page")
		n := strconv.Itoa(page)
		info, err := x.o.Runner.Run(ctx, "pdfinfo", "-f", n, "-l", n, "--", path)
		if err == nil {
			_, err = x.o.Runner.Run(ctx, "pdftoppm", "-f", n, "-l", n, "-singlefile", "-gray", "-png", "-r", strconv.Itoa(dpi(info, x.o.PageSide)),
				"-W", strconv.Itoa(x.o.PageSide), "-H", strconv.Itoa(x.o.PageSide), "--", path, base)
		}
		if err == nil {
			var out []byte
			out, err = x.o.Runner.Run(ctx, "tesseract", base+".png", "stdout", "-l", x.o.Languages, "--psm", "3")
			_ = os.Remove(base + ".png")
			if err == nil || errors.Is(err, ErrToolOutput) {
				texts = append(texts, tidy(string(out)))
				read = page
				continue
			}
		}
		if read > 0 && ctx.Err() != nil {
			break
		}
		return "", 0, fault(ctx, err)
	}
	return strings.Join(texts, "\n\n"), read, nil
}

// photo reads a picture by OCR. The picture is decoded here, its size checked first, and only its
// first frame, as a plain grayscale PNG, goes to tesseract: a TIFF can hold more pages than its
// first one says, and the image libraries under tesseract never parse what a sender made.
func (x *Extractor) photo(ctx context.Context, path string) (Result, error) {
	f, err := os.Open(path)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = f.Close() }()
	cfg, _, err := image.DecodeConfig(f)
	switch {
	case err != nil:
		return Result{}, ErrUnreadable
	case cfg.Width <= 0 || cfg.Height <= 0:
		return Result{}, ErrUnreadable
	case cfg.Width > x.o.MaxPixels/cfg.Height:
		return Result{}, ErrTooLarge
	case cfg.ColorModel == color.CMYKModel && cfg.Width > x.o.MaxPixels/2/cfg.Height:
		// A CMYK JPEG takes about twice the memory per pixel to decode.
		return Result{}, ErrTooLarge
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return Result{}, err
	}
	img, _, err := image.Decode(f)
	if err != nil {
		return Result{}, ErrUnreadable
	}
	b := img.Bounds()
	if b.Dx() != cfg.Width || b.Dy() != cfg.Height {
		return Result{}, ErrUnreadable
	}
	gray := image.NewGray(b)
	draw.Draw(gray, b, img, b.Min, draw.Src)
	dir, err := os.MkdirTemp(x.o.TempDir, "photo-")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	flat := filepath.Join(dir, "photo.png")
	out, err := os.Create(flat)
	if err != nil {
		return Result{}, err
	}
	err = png.Encode(out, gray)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return Result{}, err
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	text, err := x.o.Runner.Run(ctx, "tesseract", flat, "stdout", "-l", x.o.Languages, "--psm", "3")
	if err != nil && !errors.Is(err, ErrToolOutput) {
		return Result{}, fault(ctx, err)
	}
	return Result{Kind: Image, Method: OCR, Pages: 1, PagesRead: 1, Text: tidy(string(text)), Truncated: errors.Is(err, ErrToolOutput)}, nil
}

// word reads the words of a Word file's main part, paragraph by paragraph.
func (x *Extractor) word(ctx context.Context, path string) (Result, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return Result{}, ErrUnreadable
	}
	defer func() { _ = z.Close() }()
	var doc, app *zip.File
	for _, f := range z.File {
		switch f.Name {
		case "word/document.xml":
			doc = f
		case "docProps/app.xml":
			app = f
		}
	}
	if doc == nil {
		return Result{}, ErrUnsupported
	}
	if doc.UncompressedSize64 > uint64(x.o.MaxWordXML) {
		return Result{}, ErrTooLarge
	}
	rc, err := doc.Open()
	if err != nil {
		return Result{}, ErrUnreadable
	}
	defer func() { _ = rc.Close() }()
	var b strings.Builder
	dec := xml.NewDecoder(io.LimitReader(rc, x.o.MaxWordXML))
	inText := false
	depth := 0
	for read := 0; b.Len() < x.o.MaxChars*4; read++ {
		if read%4096 == 0 && ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		// RawToken, with the depth counted here, keeps no stack of open elements, which a part
		// of nothing but opening tags would grow to many times its own size.
		tok, err := dec.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Result{}, ErrUnreadable
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth++; depth > maxWordDepth {
				return Result{}, ErrUnreadable
			}
			switch t.Name.Local {
			case "t":
				inText = true
			case "tab":
				b.WriteByte('\t')
			case "br", "cr":
				b.WriteByte('\n')
			}
		case xml.EndElement:
			depth = max(depth-1, 0)
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				b.WriteByte('\n')
			}
		case xml.CharData:
			if inText {
				b.Write(t)
			}
		}
	}
	pages := wordPages(app, x.o.MaxWordXML)
	return Result{Kind: DOCX, Method: Word, Pages: pages, PagesRead: pages, Text: tidy(b.String())}, nil
}

// maxWordDepth is the deepest a Word file's elements may nest; real ones stay under a few dozen.
const maxWordDepth = 256

var appPagesRe = regexp.MustCompile(`<Pages>(\d{1,5})</Pages>`)

func wordPages(app *zip.File, limit int64) int {
	if app == nil || app.UncompressedSize64 > uint64(limit) {
		return 0
	}
	rc, err := app.Open()
	if err != nil {
		return 0
	}
	defer func() { _ = rc.Close() }()
	raw, err := io.ReadAll(io.LimitReader(rc, 1<<20))
	if err != nil {
		return 0
	}
	if m := appPagesRe.FindSubmatch(raw); m != nil {
		n, _ := strconv.Atoi(string(m[1]))
		return n
	}
	return 0
}

func (x *Extractor) plain(path string) (Result, error) {
	f, err := os.Open(path)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = f.Close() }()
	limit := int64(x.o.MaxChars) * 4
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return Result{}, err
	}
	over := int64(len(raw)) > limit
	if over {
		raw = raw[:limit]
	}
	return Result{Kind: Text, Method: Plain, Pages: 1, PagesRead: 1, Text: tidy(strings.TrimPrefix(string(raw), "\ufeff")), Truncated: over}, nil
}

func (x *Extractor) clip(s string, truncated bool) (string, bool) {
	if utf8.RuneCountInString(s) <= x.o.MaxChars {
		return s, truncated
	}
	return strings.TrimSpace(string([]rune(s)[:x.o.MaxChars])), true
}

// fault is err as the reason a file gave no text: the time ran out, or a tool could not read it.
func fault(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return err
	}
	return fmt.Errorf("%w: %w", ErrUnreadable, err)
}

var (
	spacesRe = regexp.MustCompile(`[ \t\x{00a0}]{2,}`)
	blanksRe = regexp.MustCompile(`\n{3,}`)
)

// tidy is text with its lines trimmed, long runs of spaces cut to two, at most one blank line
// together, and nothing that is neither text nor a line break.
func tidy(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\r\n", "\n"), "")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\r' || r == '\f' || r == '\v':
			return '\n'
		case unicode.IsControl(r), r == '\ufeff', r == '\ufffd':
			return -1
		}
		return r
	}, s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = spacesRe.ReplaceAllString(strings.TrimRightFunc(l, unicode.IsSpace), "  ")
	}
	return strings.TrimSpace(blanksRe.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

func visible(s string) int {
	n := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

// sparse is true when a PDF's own text is too thin for its pages to be anything but pictures,
// as a scan's are.
func sparse(text string, pages int) bool { return visible(text) < 40*max(pages, 1) }
