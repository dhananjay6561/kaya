package google

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ScopeDriveFile lets Kaya add files to Drive and see and share only the files it added itself:
// nothing else in DJ's Drive can be listed, read or changed with it.
const ScopeDriveFile = "https://www.googleapis.com/auth/drive.file"

// DriveURL is where the Drive API is.
const DriveURL = "https://www.googleapis.com"

// uploadTimeout bounds one upload.
const uploadTimeout = 5 * time.Minute

// Drive adds files to DJ's Google Drive and shares the ones it added.
type Drive struct {
	Tokens TokenSource
	// BaseURL is the API's address; empty means DriveURL.
	BaseURL string
	// HTTP is the client used; nil means one with a 15 second timeout (uploads get longer).
	HTTP *http.Client
}

// DriveFile is a file Kaya added to Drive.
type DriveFile struct {
	ID      string
	Name    string
	MIME    string
	Size    int64
	Created time.Time
	// Open says anyone with the link can view it.
	Open bool
}

// NewFile is a file to add.
type NewFile struct {
	// Key names the upload: a second upload with the same key adds nothing and returns the first.
	Key  string
	Name string
	MIME string
	Size int64
	// Content is read once, to its end.
	Content io.Reader
}

var (
	fileIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{10,100}$`)
	keyRe    = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	mimeRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]{0,60}/[a-z0-9][a-z0-9.+-]{0,60}$`)
)

// ValidFileID says whether id has the shape of a Drive file's id.
func ValidFileID(id string) bool { return fileIDRe.MatchString(id) }

// FileLink is the address a Drive file opens at, built here and never taken from an answer.
func FileLink(id string) string {
	if !ValidFileID(id) {
		return ""
	}
	return "https://drive.google.com/file/d/" + id + "/view"
}

// FileType is a type Drive is told a file has: mime when it is a plain one, else the type of
// unknown bytes. A Google type is never passed on, since it would make Drive turn the file into
// a document of its own kind.
func FileType(mime string) string {
	mime = strings.ToLower(strings.TrimSpace(mime))
	if !mimeRe.MatchString(mime) || strings.HasPrefix(mime, "application/vnd.google-apps") {
		return "application/octet-stream"
	}
	return mime
}

func (d *Drive) api() api { return api{tokens: d.Tokens, http: d.HTTP, name: "drive"} }

func (d *Drive) base() string { return cmp.Or(strings.TrimRight(d.BaseURL, "/"), DriveURL) }

type driveJSON struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	MIME    string `json:"mimeType"`
	Size    string `json:"size"`
	Created string `json:"createdTime"`
	Trashed bool   `json:"trashed"`
	Perms   []struct {
		Type string `json:"type"`
	} `json:"permissions"`
}

const fileFields = "id,name,mimeType,size,createdTime,permissions/type"

func (j driveJSON) file() DriveFile {
	f := DriveFile{ID: j.ID, Name: j.Name, MIME: j.MIME}
	f.Size, _ = strconv.ParseInt(j.Size, 10, 64)
	f.Created, _ = time.Parse(time.RFC3339, j.Created)
	for _, p := range j.Perms {
		// Anything but a named user counts as open: the whole web, or everyone in a domain.
		f.Open = f.Open || p.Type != "user"
	}
	return f
}

// list returns the files Kaya added that match q, newest first.
func (d *Drive) list(ctx context.Context, email, q string, limit int) ([]DriveFile, bool, error) {
	var out struct {
		Next  string      `json:"nextPageToken"`
		Files []driveJSON `json:"files"`
	}
	err := d.api().call(ctx, email, http.MethodGet, d.base()+"/drive/v3/files", url.Values{
		"q": {q}, "orderBy": {"createdTime desc"}, "pageSize": {strconv.Itoa(limit)}, "spaces": {"drive"},
		"fields": {"nextPageToken,files(" + fileFields + ")"},
	}, nil, &out)
	if err != nil {
		return nil, false, err
	}
	files := make([]DriveFile, 0, len(out.Files))
	for _, j := range out.Files {
		if ValidFileID(j.ID) && len(files) < limit {
			files = append(files, j.file())
		}
	}
	return files, out.Next != "", nil
}

// Files lists the files Kaya added to the account's Drive, newest first, at most limit, and
// whether there were more.
func (d *Drive) Files(ctx context.Context, email string, limit int) ([]DriveFile, bool, error) {
	return d.list(ctx, email, "trashed = false", limit)
}

// File returns one file Kaya added, by id.
func (d *Drive) File(ctx context.Context, email, id string) (DriveFile, error) {
	if !ValidFileID(id) {
		return DriveFile{}, &Error{Status: http.StatusNotFound, Code: "notFound"}
	}
	var j driveJSON
	err := d.api().call(ctx, email, http.MethodGet, d.base()+"/drive/v3/files/"+id, url.Values{"fields": {fileFields + ",trashed"}}, nil, &j)
	if err != nil {
		return DriveFile{}, err
	}
	if j.ID != id || j.Trashed {
		return DriveFile{}, &Error{Status: http.StatusNotFound, Code: "notFound"}
	}
	return j.file(), nil
}

// Upload adds a file to the account's Drive, private to its owner. With a Key, a file already
// added under it is returned as it is and nothing is sent again.
func (d *Drive) Upload(ctx context.Context, email string, f NewFile) (DriveFile, error) {
	name := strings.Join(strings.Fields(f.Name), " ")
	if name == "" || f.Size <= 0 || f.Content == nil || f.Key != "" && !keyRe.MatchString(f.Key) {
		return DriveFile{}, errors.New("a file to add needs a name, a size, its bytes and a plain key")
	}
	meta := map[string]any{"name": name, "mimeType": FileType(f.MIME)}
	if f.Key != "" {
		found, _, err := d.list(ctx, email, "appProperties has { key='kaya' and value='"+f.Key+"' } and trashed = false", 1)
		if err != nil {
			return DriveFile{}, err
		}
		if len(found) > 0 {
			return found[0], nil
		}
		meta["appProperties"] = map[string]string{"kaya": f.Key}
	}
	described, err := json.Marshal(meta)
	if err != nil {
		return DriveFile{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, uploadTimeout)
	defer cancel()
	a := d.api()
	header, _, err := a.send(ctx, email, http.MethodPost, d.base()+"/upload/drive/v3/files?uploadType=resumable&fields="+url.QueryEscape(fileFields), http.Header{
		"Content-Type": {"application/json; charset=UTF-8"}, "X-Upload-Content-Type": {FileType(f.MIME)},
		"X-Upload-Content-Length": {strconv.FormatInt(f.Size, 10)},
	}, described)
	if err != nil {
		return DriveFile{}, err
	}
	// Google answers with the address to send the bytes to. It is used only when it is the upload
	// address asked, so the file and the token can go nowhere else.
	session := header.Get("Location")
	if !strings.HasPrefix(session, d.base()+"/upload/drive/v3/files?") || strings.ContainsAny(session, "#\\ ") {
		return DriveFile{}, errors.New("drive gave no address to upload to")
	}
	token, err := d.Tokens.Token(ctx, email)
	if err != nil {
		return DriveFile{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, session, io.LimitReader(f.Content, f.Size))
	if err != nil {
		return DriveFile{}, errors.New("could not build the request to drive")
	}
	req.ContentLength = f.Size
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", FileType(f.MIME))
	client := a.client()
	client.Timeout = 0
	res, err := client.Do(req)
	if err != nil {
		return DriveFile{}, a.unreached(err)
	}
	answer, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	_ = res.Body.Close()
	if err != nil {
		return DriveFile{}, fmt.Errorf("could not read the answer of drive: %w", err)
	}
	if err := refusal(res.StatusCode, answer); err != nil {
		return DriveFile{}, err
	}
	var j driveJSON
	if err := json.Unmarshal(answer, &j); err != nil || !ValidFileID(j.ID) {
		return DriveFile{}, errors.New("the answer of drive was not a file")
	}
	return j.file(), nil
}

// Share lets anyone who has a file's link view it, without finding it by search.
func (d *Drive) Share(ctx context.Context, email, id string) error {
	if !ValidFileID(id) {
		return &Error{Status: http.StatusNotFound, Code: "notFound"}
	}
	return d.api().call(ctx, email, http.MethodPost, d.base()+"/drive/v3/files/"+id+"/permissions", url.Values{"fields": {"id"}},
		map[string]any{"role": "reader", "type": "anyone", "allowFileDiscovery": false}, nil)
}
