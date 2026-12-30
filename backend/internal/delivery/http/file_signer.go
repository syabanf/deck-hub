package http

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// uploadsPrefix is the path stored files are addressed by, in the database and
// on the wire alike.
const uploadsPrefix = "/uploads/"

// FileSigner issues and checks the links stored files are opened with.
//
// A Bearer token cannot guard them: an <img>, a <video> and a download link
// send no headers. So the permission travels in the URL. Whoever may read a deck gets links to that deck's files,
// good for a day or two, and a path on its own opens nothing.
type FileSigner struct {
	key []byte
	now func() time.Time
}

// NewFileSigner derives its key from the JWT secret, under its own label, so
// there is no extra secret to configure and neither kind of signature can be
// passed off as the other.
func NewFileSigner(secret string) *FileSigner {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("wit-backend/file-links/v1"))
	return &FileSigner{key: mac.Sum(nil), now: time.Now}
}

// Sign returns path with an expiry and signature attached. Anything that does
// not name one stored file returns "": a YouTube link, an empty cover, or a
// path with a directory in it.
//
// The expiry lands on a UTC midnight, between 24 and 48 hours ahead, instead
// of a fixed distance from now. The same file therefore keeps the same URL for
// a whole day, which is what lets a browser reuse the covers it already has.
func (s *FileSigner) Sign(path string) string {
	name, ours := strings.CutPrefix(path, uploadsPrefix)
	if s == nil || !ours || name == "" || strings.ContainsAny(name, "/?#") {
		return ""
	}
	exp := strconv.FormatInt(s.now().UTC().Truncate(24*time.Hour).Add(48*time.Hour).Unix(), 10)
	return path + "?" + url.Values{"exp": {exp}, "sig": {s.signature(path, exp)}}.Encode()
}

// Valid reports whether r carries a live signature for the exact file it asks
// for. A nil signer refuses everything: a missing dependency must not open the
// directory.
func (s *FileSigner) Valid(r *http.Request) bool {
	if s == nil {
		return false
	}
	q := r.URL.Query()
	exp := q.Get("exp")
	unix, err := strconv.ParseInt(exp, 10, 64)
	if err != nil || !s.now().Before(time.Unix(unix, 0)) {
		return false
	}
	return hmac.Equal([]byte(q.Get("sig")), []byte(s.signature(r.URL.Path, exp)))
}

func (s *FileSigner) signature(path, exp string) string {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(path + "\n" + exp))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
