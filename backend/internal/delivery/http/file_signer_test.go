package http

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func signerAt(secret string, at time.Time) *FileSigner {
	s := NewFileSigner(secret)
	s.now = func() time.Time { return at }
	return s
}

func TestFileSigner(t *testing.T) {
	noon := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	s := signerAt("secret", noon)
	link := s.Sign("/uploads/a.pdf")
	valid := func(s *FileSigner, target string) bool {
		return s.Valid(httptest.NewRequest("GET", target, nil))
	}

	if !valid(s, link) {
		t.Fatalf("fresh link refused: %s", link)
	}
	if !valid(s, link+"&download=Deck.pdf") {
		t.Fatal("a download name must not break the signature")
	}
	if !valid(signerAt("secret", noon.Add(24*time.Hour)), link) {
		t.Fatal("link died within 24 hours")
	}

	refused := map[string]string{
		"no signature":      "/uploads/a.pdf",
		"directory index":   "/uploads/",
		"another file":      strings.Replace(link, "a.pdf", "b.pdf", 1),
		"altered expiry":    strings.Replace(link, "exp=1", "exp=2", 1),
		"altered signature": strings.Replace(link, "sig=", "sig=x", 1),
	}
	for name, target := range refused {
		if valid(s, target) {
			t.Errorf("%s was accepted: %s", name, target)
		}
	}
	if valid(signerAt("secret", noon.Add(48*time.Hour)), link) {
		t.Error("expired link was accepted")
	}
	if valid(signerAt("other", noon), link) {
		t.Error("link signed with another secret was accepted")
	}
	if valid(nil, link) {
		t.Error("a nil signer must refuse everything")
	}

	if again := signerAt("secret", noon.Add(6*time.Hour)).Sign("/uploads/a.pdf"); again != link {
		t.Error("the URL changed within one day, so browsers would refetch every cover")
	}
	for _, p := range []string{"", "https://youtu.be/x", "/uploads/a.pdf?x=1", "/uploads/", "/uploads/../x"} {
		if got := s.Sign(p); got != "" {
			t.Errorf("Sign(%q) = %q, want empty", p, got)
		}
	}
}
