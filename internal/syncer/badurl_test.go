package syncer

import (
	"testing"
	"time"
)

// A malformed server URL (a control character, a bad escape) used to make http.NewRequest
// fail silently and the next line dereference a nil request.
func TestBadServerURLIsAnErrorNotAPanic(t *testing.T) {
	bad := "http://exa mple.com/\x7f"
	if _, err := Verify(bad, "tok", nil); err == nil {
		t.Fatal("Verify accepted a malformed URL")
	}
	s := &Syncer{Cfg: Config{Server: bad, Token: "t"}, Now: time.Now}
	if err := s.post("/api/v1/sync", map[string]string{}, nil); err == nil {
		t.Fatal("post accepted a malformed URL")
	}
	if _, err := FetchHackatime("http://bad\x00host", "k", time.Now(), time.Now(), nil); err == nil {
		t.Fatal("FetchHackatime accepted a malformed URL")
	}
}
