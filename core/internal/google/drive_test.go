package google

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func newDrive(t *testing.T, routes map[string]func(http.ResponseWriter, *http.Request)) (*Drive, *calendarFake) {
	t.Helper()
	c, f, tk := newCalendar(t, routes)
	return &Drive{Tokens: tk, BaseURL: c.BaseURL}, f
}

const driveFileJSON = `{"id":"1AbCdEfGhIjKlMnOpQrStUv","name":"admit card.pdf","mimeType":"application/pdf","size":"2048","createdTime":"2026-12-06T08:32:00Z","permissions":[{"type":"user"}]}`

func session(location func(r *http.Request) string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", location(r))
		w.WriteHeader(http.StatusOK)
	}
}

func own(r *http.Request) string {
	return "http://" + r.Host + "/upload/drive/v3/files?uploadType=resumable&upload_id=abc123"
}

func TestUploadAddsAPrivateFileOnceUnderItsKey(t *testing.T) {
	d, f := newDrive(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /drive/v3/files":         answer(`{"files":[]}`),
		"POST /upload/drive/v3/files": session(own),
		"PUT /upload/drive/v3/files":  answer(driveFileJSON),
	})
	got, err := d.Upload(bg, "dev@example.com", NewFile{
		Key: "0b6f3c1e-1111-4222-8333-444455556666", Name: " admit\ncard.pdf ", MIME: "Application/PDF", Size: 9, Content: strings.NewReader("%PDF-1.7\nand more that must not go"),
	})
	if err != nil || got.ID != "1AbCdEfGhIjKlMnOpQrStUv" || got.Name != "admit card.pdf" || got.Size != 2048 || got.Open || got.Created.IsZero() {
		t.Fatalf("got %+v, %v", got, err)
	}
	if len(f.requests) != 3 {
		t.Fatalf("%d requests", len(f.requests))
	}
	if q := f.requests[0].URL.Query().Get("q"); q != "appProperties has { key='kaya' and value='0b6f3c1e-1111-4222-8333-444455556666' } and trashed = false" {
		t.Fatalf("looked for an earlier upload with %q", q)
	}
	var meta struct {
		Name, MimeType string
		AppProperties  map[string]string
		Parents        []string
	}
	start := f.requests[1]
	if err := json.Unmarshal([]byte(f.bodies[1]), &meta); err != nil || meta.Name != "admit card.pdf" || meta.MimeType != "application/pdf" ||
		meta.AppProperties["kaya"] != "0b6f3c1e-1111-4222-8333-444455556666" || len(meta.Parents) != 0 {
		t.Fatalf("described as %s, %v", f.bodies[1], err)
	}
	if start.Header.Get("X-Upload-Content-Length") != "9" || start.Header.Get("X-Upload-Content-Type") != "application/pdf" || start.Header.Get("Authorization") != "Bearer tok-1" {
		t.Fatalf("start headers %v", start.Header)
	}
	put := f.requests[2]
	if f.bodies[2] != "%PDF-1.7\n" || put.Header.Get("Content-Type") != "application/pdf" || put.URL.Query().Get("upload_id") != "abc123" ||
		!strings.Contains(start.URL.Query().Get("fields"), "id") || put.URL.Query().Get("fields") != "" {
		t.Fatalf("sent %q to %s as %s", f.bodies[2], put.URL, put.Header.Get("Content-Type"))
	}

	again, f2 := newDrive(t, map[string]func(http.ResponseWriter, *http.Request){"GET /drive/v3/files": answer(`{"files":[` + driveFileJSON + `]}`)})
	got, err = again.Upload(bg, "dev@example.com", NewFile{Key: "0b6f3c1e-1111-4222-8333-444455556666", Name: "admit card.pdf", Size: 9, Content: strings.NewReader("%PDF-1.7\n")})
	if err != nil || got.ID != "1AbCdEfGhIjKlMnOpQrStUv" || len(f2.requests) != 1 {
		t.Fatalf("a second upload under the same key must add nothing: %+v, %v, %d requests", got, err, len(f2.requests))
	}
}

func TestUploadSendsTheFileOnlyToTheAddressItAskedFor(t *testing.T) {
	for name, location := range map[string]func(*http.Request) string{
		"another host": func(*http.Request) string { return "https://evil.example/upload/drive/v3/files?upload_id=x" },
		"a host that starts the same": func(r *http.Request) string {
			return "http://" + r.Host + ".evil.example/upload/drive/v3/files?upload_id=x"
		},
		"another path":        func(r *http.Request) string { return "http://" + r.Host + "/drive/v3/files/abc/permissions?x=1" },
		"none":                func(*http.Request) string { return "" },
		"one with a fragment": func(r *http.Request) string { return own(r) + "#x" },
	} {
		d, f := newDrive(t, map[string]func(http.ResponseWriter, *http.Request){
			"POST /upload/drive/v3/files": session(location),
			"PUT /upload/drive/v3/files":  answer(driveFileJSON),
		})
		_, err := d.Upload(bg, "dev@example.com", NewFile{Name: "a.pdf", Size: 3, Content: strings.NewReader("abc")})
		if err == nil || len(f.requests) != 1 {
			t.Errorf("%s: %v after %d requests; the bytes and the token must not be sent", name, err, len(f.requests))
		}
	}
	d, f := newDrive(t, nil)
	for _, bad := range []NewFile{
		{Name: "a.pdf", Size: 0, Content: strings.NewReader("")},
		{Name: " ", Size: 1, Content: strings.NewReader("a")},
		{Name: "a.pdf", Size: 1},
		{Key: "x' or name contains '", Name: "a.pdf", Size: 1, Content: strings.NewReader("a")},
	} {
		if _, err := d.Upload(bg, "dev@example.com", bad); err == nil || len(f.requests) != 0 {
			t.Errorf("%+v: %v, %d requests", bad, err, len(f.requests))
		}
	}
}

func TestATypeDriveWouldConvertIsNeverPassedOn(t *testing.T) {
	for in, want := range map[string]string{
		"application/pdf": "application/pdf", "IMAGE/JPEG": "image/jpeg", "": "application/octet-stream",
		"application/vnd.google-apps.script": "application/octet-stream", "application/vnd.google-apps.document": "application/octet-stream",
		"text/html; charset=utf-8": "application/octet-stream", "a/b\r\nX-Evil: 1": "application/octet-stream",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"application/vnd.ms-excel": "application/vnd.ms-excel",
	} {
		if got := FileType(in); got != want {
			t.Errorf("FileType(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShareOpensOneFileToItsLinkAndFilesListsOnlyWhatLooksLikeAFile(t *testing.T) {
	d, f := newDrive(t, map[string]func(http.ResponseWriter, *http.Request){
		"POST /drive/v3/files/1AbCdEfGhIjKlMnOpQrStUv/permissions": answer(`{"id":"anyoneWithLink"}`),
		"GET /drive/v3/files": answer(`{"nextPageToken":"n","files":[` + driveFileJSON + `,
			{"id":"../../about","name":"x"},
			{"id":"1ZyXwVuTsRqPoNmLkJiHgFe","name":"deck.pptx","size":"5","createdTime":"2026-12-05T08:32:00Z","permissions":[{"type":"user"},{"type":"anyone"}]}]}`),
		"GET /drive/v3/files/1AbCdEfGhIjKlMnOpQrStUv": answer(driveFileJSON),
		"GET /drive/v3/files/1ZyXwVuTsRqPoNmLkJiHgFe": answer(`{"id":"1ZyXwVuTsRqPoNmLkJiHgFe","name":"deck.pptx","trashed":true}`),
	})
	if err := d.Share(bg, "dev@example.com", "1AbCdEfGhIjKlMnOpQrStUv"); err != nil {
		t.Fatal(err)
	}
	var perm map[string]any
	if err := json.Unmarshal([]byte(f.bodies[0]), &perm); err != nil || perm["role"] != "reader" || perm["type"] != "anyone" || perm["allowFileDiscovery"] != false || len(perm) != 3 {
		t.Fatalf("shared as %s", f.bodies[0])
	}
	if err := d.Share(bg, "dev@example.com", "../x"); err == nil || len(f.requests) != 1 {
		t.Fatalf("an id that is no id was asked for: %v", err)
	}
	files, more, err := d.Files(bg, "dev@example.com", 10)
	if err != nil || !more || len(files) != 2 || files[0].Open || !files[1].Open || files[1].Name != "deck.pptx" {
		t.Fatalf("files %+v, more %v, %v", files, more, err)
	}
	q := f.requests[1].URL.Query()
	if q.Get("q") != "trashed = false" || q.Get("orderBy") != "createdTime desc" || q.Get("pageSize") != "10" || strings.Contains(q.Get("fields"), "webViewLink") {
		t.Fatalf("list query %v", q)
	}
	if got, err := d.File(bg, "dev@example.com", "1AbCdEfGhIjKlMnOpQrStUv"); err != nil || got.Name != "admit card.pdf" {
		t.Fatalf("file %+v, %v", got, err)
	}
	var refused *Error
	if _, err := d.File(bg, "dev@example.com", "1ZyXwVuTsRqPoNmLkJiHgFe"); !errors.As(err, &refused) || refused.Status != 404 {
		t.Fatalf("a binned file: %v", err)
	}
	if FileLink("1AbCdEfGhIjKlMnOpQrStUv") != "https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQrStUv/view" || FileLink("a/b") != "" {
		t.Fatal("a link is built from a checked id only")
	}
}

func TestDriveWithoutLeaveIsNoAccess(t *testing.T) {
	d, _ := newDrive(t, map[string]func(http.ResponseWriter, *http.Request){
		"GET /drive/v3/files": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"errors":[{"reason":"insufficientPermissions"}],"status":"PERMISSION_DENIED"}}`))
		},
	})
	if _, _, err := d.Files(bg, "dev@example.com", 5); !errors.Is(err, ErrNoAccess) {
		t.Fatalf("got %v", err)
	}
}
