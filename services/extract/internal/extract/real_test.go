package extract

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// These run the real tools, which the service's image has; elsewhere they are skipped.
func realExtractor(t *testing.T) *Extractor {
	t.Helper()
	for _, tool := range []string{"pdfinfo", "pdftotext", "pdftoppm", "tesseract"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed here; the image's test stage runs this", tool)
		}
	}
	return newExtractor(t, ExecRunner{MaxOutput: 8 << 20, Timeout: time.Minute, Env: []string{"PATH=/usr/bin:/bin", "OMP_THREAD_LIMIT=1"}}, Options{})
}

func TestRealPDFTextLayer(t *testing.T) {
	x := realExtractor(t)
	got, err := x.File(bg, writeFile(t, "admit.pdf", textPDF("ADMIT CARD", "Venue: Example Public School, Sector 9", "Reporting time: 08:30 AM")))
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != TextLayer || got.Pages != 1 || !strings.Contains(got.Text, "Venue: Example Public School, Sector 9") {
		t.Errorf("got %+v", got)
	}
}

func TestRealScannedPDFIsOCRed(t *testing.T) {
	x := realExtractor(t)
	got, err := x.File(bg, writeFile(t, "scan.pdf", scanPDF(t, "HALL TICKET", "REPORTING TIME 0830")))
	if err != nil {
		t.Fatal(err)
	}
	if up := strings.ToUpper(got.Text); got.Method != OCR || !strings.Contains(up, "HALL") || !strings.Contains(up, "REPORTING") {
		t.Errorf("got %+v", got)
	}
}

func TestRealPhotoIsOCRed(t *testing.T) {
	x := realExtractor(t)
	got, err := x.File(bg, writeFile(t, "photo.png", pngOf(t, picture(4, "REPORTING TIME 0830", "GATE 2"))))
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != OCR || !strings.Contains(strings.ToUpper(got.Text), "REPORTING TIME") {
		t.Errorf("got %+v", got)
	}
}

func TestRealDamagedPDFIsUnreadable(t *testing.T) {
	x := realExtractor(t)
	if _, err := x.File(bg, writeFile(t, "bad.pdf", []byte("%PDF-1.4\nthis is not a pdf at all"))); err == nil {
		t.Error("a damaged PDF gave text")
	}
}
