package extract

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var bg = context.Background()

type call struct {
	name string
	args []string
}

// fakeRunner answers each tool with what reply returns for it, and records the calls.
type fakeRunner struct {
	mu    sync.Mutex
	calls []call
	reply func(name string, args []string) ([]byte, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call{name, args})
	f.mu.Unlock()
	return f.reply(name, args)
}

func (f *fakeRunner) names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, c.name)
	}
	return out
}

func newExtractor(t *testing.T, r Runner, o Options) *Extractor {
	t.Helper()
	o.Runner = r
	o.TempDir = t.TempDir()
	x, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

func TestSniffGoesByTheFirstBytes(t *testing.T) {
	for name, c := range map[string]struct {
		head []byte
		want Kind
	}{
		"pdf":          {[]byte("%PDF-1.7\n..."), PDF},
		"png":          {[]byte("\x89PNG\r\n\x1a\n...."), Image},
		"jpeg":         {[]byte("\xff\xd8\xff\xe0..JFIF"), Image},
		"webp":         {[]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), Image},
		"tiff":         {[]byte("II*\x00...."), Image},
		"zip":          {[]byte("PK\x03\x04...."), DOCX},
		"text":         {[]byte("Venue: Hall 3\nReporting time 9:00\n"), Text},
		"hindi":        {[]byte("परीक्षा केंद्र: सेक्टर 9"), Text},
		"cut inside":   {[]byte("परी")[:5], Text},
		"binary":       {[]byte("\x00\x01\x02\x03"), Unknown},
		"empty":        {nil, Unknown},
		"mp4":          {[]byte("\x00\x00\x00\x18ftypmp42"), Unknown},
		"control junk": {[]byte(strings.Repeat("\x01\x02a", 50)), Unknown},
	} {
		if got := Sniff(c.head); got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestCleanKeepsWordsAndDropsNoise(t *testing.T) {
	in := "Name:\u00a0\u00a0\u00a0\u00a0Example Person   \r\n\n\n\n\nVenue:          Hall\x07 3\ufeff\f Page two\t \n"
	want := "Name:  Example Person\n\nVenue:  Hall 3\n Page two"
	if got := tidy(in); got != want {
		t.Errorf("tidy:\n got %q\nwant %q", got, want)
	}
}

func pdfReplies(info, layer string, ocr func(page string) ([]byte, error)) func(string, []string) ([]byte, error) {
	return func(name string, args []string) ([]byte, error) {
		switch name {
		case "pdfinfo":
			return []byte(info), nil
		case "pdftotext":
			return []byte(layer), nil
		case "pdftoppm":
			base := args[len(args)-1]
			return nil, os.WriteFile(base+".png", []byte(args[1]), 0o600)
		case "tesseract":
			page, _ := os.ReadFile(args[0])
			return ocr(string(page))
		}
		return nil, errors.New("unexpected tool " + name)
	}
}

func TestPDFWithItsOwnTextIsNotScanned(t *testing.T) {
	layer := strings.Repeat("Admit card for the entrance test. ", 4) + "\fVenue: Example Public School, Sector 9\f"
	r := &fakeRunner{reply: pdfReplies("Title: x\nPages:          2\nEncrypted: no\n", layer, nil)}
	x := newExtractor(t, r, Options{})
	got, err := x.File(bg, writeFile(t, "a", []byte("%PDF-1.7\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != PDF || got.Method != TextLayer || got.Pages != 2 || got.PagesRead != 2 || got.Truncated {
		t.Errorf("got %+v", got)
	}
	if !strings.Contains(got.Text, "Venue: Example Public School") || strings.Contains(got.Text, "\f") {
		t.Errorf("text %q", got.Text)
	}
	if names := r.names(); !slices.Equal(names, []string{"pdfinfo", "pdftotext"}) {
		t.Errorf("tools run: %v", names)
	}
	if args := r.calls[1].args; !slices.Contains(args, "--") || args[slices.Index(args, "-l")+1] != "2" {
		t.Errorf("pdftotext args %v", args)
	}
}

func TestLongPDFReadsOnlyItsFirstPages(t *testing.T) {
	r := &fakeRunner{reply: pdfReplies("Pages: 400\n", strings.Repeat("Words on a page of the report. ", 400), nil)}
	x := newExtractor(t, r, Options{MaxPages: 30})
	got, err := x.File(bg, writeFile(t, "a", []byte("%PDF-1.7\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got.Pages != 400 || got.PagesRead != 30 || !got.Truncated {
		t.Errorf("got pages %d read %d truncated %v", got.Pages, got.PagesRead, got.Truncated)
	}
}

func TestScannedPDFIsReadByOCRPageByPage(t *testing.T) {
	r := &fakeRunner{reply: pdfReplies("Pages: 12\n", "\f\f\f", func(page string) ([]byte, error) {
		return []byte("Roll number 4821 page " + page + "\n"), nil
	})}
	x := newExtractor(t, r, Options{OCRPages: 3})
	got, err := x.File(bg, writeFile(t, "a", []byte("%PDF-1.4\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != OCR || got.Pages != 12 || got.PagesRead != 3 || !got.Truncated {
		t.Errorf("got %+v", got)
	}
	for _, page := range []string{"page 1", "page 2", "page 3"} {
		if !strings.Contains(got.Text, page) {
			t.Errorf("%s missing from %q", page, got.Text)
		}
	}
	for _, c := range r.calls {
		if c.name == "pdftoppm" && (!slices.Contains(c.args, "-W") || c.args[slices.Index(c.args, "-r")+1] != "200") {
			t.Errorf("a page was drawn at the size the PDF chose: %v", c.args)
		}
	}
	if left, _ := os.ReadDir(x.o.TempDir); len(left) != 0 {
		t.Errorf("drawn pages were left behind: %v", left)
	}
}

func TestScanDotsFollowThePageSize(t *testing.T) {
	for info, want := range map[string]int{
		"Page size:      595.276 x 841.89 pts (A4)\n": 300,
		"Page size:      14400 x 14400 pts\n":         50,
		"Page size:      2000 x 1000 pts\n":           129,
		"Pages: 3\n":                                  200,
	} {
		if got := dpi([]byte(info), 3600); got != want {
			t.Errorf("%q: %d, want %d", info, got, want)
		}
	}
}

func TestScanKeepsThePagesReadBeforeTimeRunsOut(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	pages := 0
	r := &fakeRunner{reply: pdfReplies("Pages: 5\n", "", func(string) ([]byte, error) {
		if pages++; pages == 3 {
			cancel()
			return nil, context.Canceled
		}
		return []byte("Hall ticket text that was read"), nil
	})}
	x := newExtractor(t, r, Options{})
	got, err := x.File(ctx, writeFile(t, "a", []byte("%PDF-1.4\n")))
	if err != nil {
		t.Fatal(err)
	}
	if got.PagesRead != 2 || !got.Truncated || !strings.Contains(got.Text, "Hall ticket") {
		t.Errorf("got %+v", got)
	}
}

func TestScanThatReadsNothingAtAllFails(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, time.Millisecond)
	defer cancel()
	<-ctx.Done()
	r := &fakeRunner{reply: func(name string, _ []string) ([]byte, error) {
		if name == "pdfinfo" {
			return []byte("Pages: 1\n"), nil
		}
		return nil, context.DeadlineExceeded
	}}
	x := newExtractor(t, r, Options{})
	if _, err := x.File(ctx, writeFile(t, "a", []byte("%PDF-1.4\n"))); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
}

func TestDamagedPDFIsUnreadable(t *testing.T) {
	r := &fakeRunner{reply: func(string, []string) ([]byte, error) { return nil, errors.New("exit status 1") }}
	x := newExtractor(t, r, Options{})
	if _, err := x.File(bg, writeFile(t, "a", []byte("%PDF-1.4\n"))); !errors.Is(err, ErrUnreadable) {
		t.Errorf("got %v", err)
	}
	r = &fakeRunner{reply: func(string, []string) ([]byte, error) { return []byte("Producer: x\n"), nil }}
	x = newExtractor(t, r, Options{})
	if _, err := x.File(bg, writeFile(t, "a", []byte("%PDF-1.4\n"))); !errors.Is(err, ErrUnreadable) {
		t.Errorf("no page count: got %v", err)
	}
}

func TestPhotoIsReadAndAHugeOneIsRefused(t *testing.T) {
	var given []byte
	r := &fakeRunner{reply: func(name string, args []string) ([]byte, error) {
		if name != "tesseract" || !slices.Equal(args[1:], []string{"stdout", "-l", "eng+hin", "--psm", "3"}) {
			return nil, errors.New("unexpected call")
		}
		given, _ = os.ReadFile(args[0])
		return []byte("Reporting time: 8:30 AM\n"), nil
	}}
	x := newExtractor(t, r, Options{})
	sent := writeFile(t, "p.png", pngOf(t, picture(1, "x")))
	got, err := x.File(bg, sent)
	if r.calls[0].args[0] == sent || !strings.HasPrefix(r.calls[0].args[0], x.o.TempDir) {
		t.Errorf("tesseract read the file as it was sent, %s, not a copy made here", r.calls[0].args[0])
	}
	if cfg, err := png.DecodeConfig(bytes.NewReader(given)); err != nil || cfg.ColorModel != color.GrayModel {
		t.Errorf("tesseract was not given a grayscale PNG: %v", err)
	}
	if left, _ := os.ReadDir(x.o.TempDir); len(left) != 0 {
		t.Errorf("the copy was left behind: %v", left)
	}
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != Image || got.Method != OCR || got.Text != "Reporting time: 8:30 AM" {
		t.Errorf("got %+v", got)
	}
	x = newExtractor(t, r, Options{MaxPixels: 100})
	if _, err := x.File(bg, writeFile(t, "p.png", pngOf(t, image.NewGray(image.Rect(0, 0, 20, 20))))); !errors.Is(err, ErrTooLarge) {
		t.Errorf("huge photo: %v", err)
	}
	if _, err := x.File(bg, writeFile(t, "p.png", []byte("\x89PNG\r\n\x1a\nnot really"))); !errors.Is(err, ErrUnreadable) {
		t.Errorf("broken photo: %v", err)
	}
}

func TestWordFileGivesItsParagraphs(t *testing.T) {
	body := `<w:p><w:r><w:t>Offer letter</w:t></w:r></w:p><w:p><w:r><w:t xml:space="preserve">Joining date: </w:t></w:r><w:r><w:t>5 January</w:t><w:tab/><w:t>Gurugram</w:t></w:r></w:p>` +
		`<w:p><w:r><w:instrText>HYPERLINK "x"</w:instrText><w:t>Line one</w:t><w:br/><w:t>Line two</w:t></w:r></w:p>`
	x := newExtractor(t, &fakeRunner{}, Options{})
	got, err := x.File(bg, writeFile(t, "a.docx", docxWith(t, body, 3)))
	if err != nil {
		t.Fatal(err)
	}
	want := "Offer letter\nJoining date: 5 January\tGurugram\nLine one\nLine two"
	if got.Kind != DOCX || got.Method != Word || got.Pages != 3 || got.Text != want {
		t.Errorf("got %+v\nwant text %q", got, want)
	}
}

func TestDeeplyNestedWordFileIsRefusedQuickly(t *testing.T) {
	x := newExtractor(t, &fakeRunner{}, Options{})
	started := time.Now()
	_, err := x.File(bg, writeFile(t, "a.docx", docxWith(t, strings.Repeat("<a>", 2_000_000), 0)))
	if !errors.Is(err, ErrUnreadable) || time.Since(started) > 5*time.Second {
		t.Errorf("got %v after %s", err, time.Since(started))
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := x.File(ctx, writeFile(t, "b.docx", docxWith(t, strings.Repeat("<w:p><w:r><w:t>x</w:t></w:r></w:p>", 10_000), 0))); !errors.Is(err, context.Canceled) {
		t.Errorf("a Word file read after its time was up: %v", err)
	}
}

func TestPDFMetadataCannotFakeThePageCount(t *testing.T) {
	info := "Title:          x\nPages:          999999999\nPage size: 1 x 1 pts\nProducer: y\nPages:          2\nPage size:      595 x 842 pts (A4)\n"
	r := &fakeRunner{reply: pdfReplies(info, strings.Repeat("Real text on the pages of the file. ", 10), func(string) ([]byte, error) { return nil, errors.New("not drawn") })}
	got, err := newExtractor(t, r, Options{}).File(bg, writeFile(t, "a", []byte("%PDF-1.7\n")))
	if err != nil || got.Pages != 2 {
		t.Fatalf("pages %d, %v", got.Pages, err)
	}
	if d := dpi([]byte(info), 3600); d != 300 {
		t.Errorf("dpi went by the planted page size: %d", d)
	}
	noOCR := func(string) ([]byte, error) { return nil, errors.New("not drawn") }
	r = &fakeRunner{reply: pdfReplies("Pages: 99999999999\n", strings.Repeat("Words on a page. ", 10), noOCR)}
	if got, err := newExtractor(t, r, Options{}).File(bg, writeFile(t, "a", []byte("%PDF-1.7\n"))); err != nil && !errors.Is(err, ErrUnreadable) || got.Pages > maxPDFPages {
		t.Errorf("a page count past the contract: %+v %v", got, err)
	}
}

func TestZipThatIsNotAWordFileIsUnsupported(t *testing.T) {
	x := newExtractor(t, &fakeRunner{}, Options{})
	raw := docxWith(t, "", 0)
	raw = []byte(strings.ReplaceAll(string(raw), "word/document.xml", "word/documenX.xml"))
	if _, err := x.File(bg, writeFile(t, "a.zip", raw)); !errors.Is(err, ErrUnsupported) {
		t.Errorf("got %v", err)
	}
	if _, err := x.File(bg, writeFile(t, "a.mp4", []byte("\x00\x00\x00\x18ftypmp42"))); !errors.Is(err, ErrUnsupported) {
		t.Errorf("video: %v", err)
	}
}

func TestPlainTextIsCutAtTheLimit(t *testing.T) {
	x := newExtractor(t, &fakeRunner{}, Options{MaxChars: 50})
	got, err := x.File(bg, writeFile(t, "a.txt", []byte("\ufeff"+strings.Repeat("seat ", 100))))
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != Text || !got.Truncated || len([]rune(got.Text)) > 50 || strings.HasPrefix(got.Text, "\ufeff") {
		t.Errorf("got %+v", got)
	}
}

func TestLanguagesMustBeTesseractNames(t *testing.T) {
	for _, l := range []string{"eng;rm -rf", "--psm", "eng+", "e"} {
		if _, err := New(Options{Runner: &fakeRunner{}, Languages: l}); err == nil {
			t.Errorf("%q was taken", l)
		}
	}
}
