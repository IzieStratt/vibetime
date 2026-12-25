package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IzieStratt/vibetime/internal/chain"
	"github.com/IzieStratt/vibetime/internal/event"
	"github.com/IzieStratt/vibetime/internal/verify"
)

// A rejected submission releases its minutes; once another submission has taken them, the
// rejected one must not be approved again (that would credit the same time twice).
func TestRejectedNotReapprovedAfterRecredit(t *testing.T) {
	e := newEnv(t)
	e.s.Rand = func() float64 { return 0 } // everything to review
	kid := e.user("rowan")
	rtok, _ := e.s.CreateUser("fraudsquad", true)
	a := e.agent(kid)
	a.session("cs2", "")
	_, first := a.submit("cs2")
	if first.VerifiedSeconds == 0 {
		t.Fatal("no verified time")
	}
	review := func(id int64, status string) (int, Submission) {
		c, b := e.call("POST", fmt.Sprintf("/api/v1/submissions/%d/review", id), rtok, map[string]any{"status": status})
		var s Submission
		json.Unmarshal(b, &s)
		return c, s
	}
	if c, s := review(first.ID, "rejected"); c != 200 || s.ReviewedAt == nil {
		t.Fatalf("reject %d %+v", c, s)
	}
	var reviewer, at sql.NullInt64
	e.s.DB.QueryRow(`SELECT reviewer_id, reviewed_at FROM submissions WHERE id = ?`, first.ID).Scan(&reviewer, &at)
	var rid int64
	e.s.DB.QueryRow(`SELECT id FROM users WHERE handle = 'fraudsquad'`).Scan(&rid)
	if !reviewer.Valid || reviewer.Int64 != rid || at.Int64 != e.s.Now().Unix() {
		t.Fatalf("reviewer %v at %v", reviewer, at)
	}
	_, second := a.submit("cs2")
	if second.VerifiedSeconds != first.VerifiedSeconds {
		t.Fatalf("released minutes should be credited again: %d vs %d", second.VerifiedSeconds, first.VerifiedSeconds)
	}
	for _, st := range []string{"approved", "partial"} {
		if c, _ := review(first.ID, st); c != 409 {
			t.Fatalf("re-%s of rejected submission whose minutes were re-credited: %d", st, c)
		}
	}
	var status string
	e.s.DB.QueryRow(`SELECT status FROM submissions WHERE id = ?`, first.ID).Scan(&status)
	if status != "rejected" {
		t.Fatal(status)
	}
	// once the other claim is rejected the minutes are free again
	if c, _ := review(second.ID, "rejected"); c != 200 {
		t.Fatal(c)
	}
	if c, s := review(first.ID, "approved"); c != 200 || *s.ApprovedSeconds != first.VerifiedSeconds {
		t.Fatalf("%d %+v", c, s)
	}
}

func TestReviewColumnsMigrateOldDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE submissions (id INTEGER PRIMARY KEY, user_id INTEGER NOT NULL, device TEXT NOT NULL,
  project TEXT NOT NULL, repo TEXT NOT NULL, from_ts INTEGER NOT NULL, to_ts INTEGER NOT NULL,
  verified_seconds INTEGER NOT NULL, approved_seconds INTEGER, status TEXT NOT NULL, risk INTEGER NOT NULL,
  result TEXT NOT NULL, bundle TEXT NOT NULL, note TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for i := 0; i < 2; i++ { // and again on an already migrated database
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`UPDATE submissions SET reviewer_id = 1, reviewed_at = 2`); err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
}

func TestSubmitLimitedBeforeDecode(t *testing.T) {
	e := newEnv(t)
	tok := e.user("rowan")
	for i := 0; i < SubmitBurst; i++ {
		if c, _ := e.call("POST", "/api/v1/submissions", tok, "garbage"); c != 400 {
			t.Fatal(c)
		}
	}
	if c, _ := e.call("POST", "/api/v1/submissions", tok, "garbage"); c != 429 {
		t.Fatalf("rate limit must apply before the body is decoded: %d", c)
	}
	e.at(e.s.Now().Add(2 * time.Minute))
	var held []func()
	for i := 0; i < e.s.SubmitConcurrency; i++ {
		rel, ok := e.s.acquireSubmit()
		if !ok {
			t.Fatal("slot")
		}
		held = append(held, rel)
	}
	if c, _ := e.call("POST", "/api/v1/submissions", tok, "garbage"); c != 503 {
		t.Fatalf("full decode slots: %d", c)
	}
	for _, rel := range held {
		rel()
	}
	if c, _ := e.call("POST", "/api/v1/submissions", tok, "garbage"); c != 400 {
		t.Fatalf("after release: %d", c)
	}
}

func readEvent(t *testing.T, rd *bufio.Reader) (Stats, error) {
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			return Stats{}, err
		}
		if d, ok := strings.CutPrefix(line, "data: "); ok {
			var st Stats
			json.Unmarshal([]byte(d), &st)
			return st, nil
		}
	}
}

// Shutdown must not hang on open live streams: CloseLive (registered with RegisterOnShutdown)
// ends them, and new ones are refused.
func TestShutdownEndsLiveStreams(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.OpenSignup = true
	ts := httptest.NewUnstartedServer(s.Handler())
	ts.Config.RegisterOnShutdown(s.CloseLive)
	ts.Start()
	defer ts.Close()
	if _, err := s.CreateUser("rowan", false); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(ts.URL + "/api/v1/users/rowan/live")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	rd := bufio.NewReader(resp.Body)
	if _, err := readEvent(t, rd); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := ts.Config.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown blocked by live stream: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("slow shutdown")
	}
	if _, err := readEvent(t, rd); err == nil {
		t.Fatal("stream still open")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// refused after CloseLive
	s2, _ := Open(filepath.Join(t.TempDir(), "s2.db"))
	defer s2.Close()
	s2.CreateUser("rowan", false)
	s2.CloseLive()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/v1/users/rowan/live", nil)
	s2.Handler().ServeHTTP(rec, req)
	if rec.Code != 503 {
		t.Fatal(rec.Code)
	}
}

// A server ReadTimeout must not cut live streams off.
func TestLiveSurvivesReadTimeout(t *testing.T) {
	e := newEnv(t)
	ts := httptest.NewUnstartedServer(e.s.Handler())
	ts.Config.ReadTimeout = 200 * time.Millisecond
	ts.Start()
	defer ts.Close()
	e.s.LiveDebounce = 0
	tok := e.user("rowan")
	resp, err := http.Get(ts.URL + "/api/v1/users/rowan/live")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	rd := bufio.NewReader(resp.Body)
	readEvent(t, rd)
	time.Sleep(600 * time.Millisecond)
	a := e.agent(tok)
	a.add(event.Event{Time: t0, Kind: event.Prompt, Project: "cs2"})
	now := t0.Add(5 * time.Minute)
	a.sync(now, SyncMinute{Project: "cs2", Minute: now.Add(-time.Minute).Unix(), Seconds: 33})
	done := make(chan Stats, 1)
	go func() { st, _ := readEvent(t, rd); done <- st }()
	select {
	case st := <-done:
		if st.TodaySeconds != 33 {
			t.Fatalf("stream ended or stale after ReadTimeout: %+v", st)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no update")
	}
}

// commitmentsFor must give verify.Verify exactly the result it gets from every commitment.
func TestWindowedCommitmentsVerifyIdentically(t *testing.T) {
	e := newEnv(t)
	tok := e.user("rowan")
	a := e.agent(tok)
	a.session("cs2", "")
	var uid int64
	e.s.DB.QueryRow(`SELECT id FROM users WHERE handle = 'rowan'`).Scan(&uid)
	ins := func(head string, at time.Time) {
		if _, err := e.s.DB.Exec(`INSERT INTO commitments(user_id, device, head, count, received_at) VALUES(?,?,?,0,?)`, uid, dev, head, at.UnixNano()); err != nil {
			t.Fatal(err)
		}
	}
	other := func(i int) string { return fmt.Sprintf("%064x", i) }
	// noise across history, a precommitted bundle head long before the window, a late commit
	// of a tail head, heads repeated, and foreign heads inside and around the window
	for i := 0; i < 200; i++ {
		ins(other(i), t0.Add(-time.Duration(i)*time.Hour))
		ins(other(1000+i), t0.Add(3*time.Hour+time.Duration(i)*time.Minute))
	}
	ins(a.links[40].Hash, t0.Add(-48*time.Hour))
	ins(a.links[len(a.links)-1].Hash, t0.Add(30*time.Hour))
	ins(a.links[10].Hash, t0.Add(10*time.Hour))
	ins(other(5000), t0.Add(30*time.Minute))
	ins(other(5001), t0.Add(2*time.Hour+verify.AnchorSlack))
	ins(other(5002), t0.Add(2*time.Hour+verify.AnchorSlack+time.Nanosecond))
	ins(other(5003), t0.Add(-time.Nanosecond))
	ins(other(5004), t0)

	rows, _ := e.s.DB.Query(`SELECT head, received_at FROM commitments WHERE user_id = ? AND device = ?`, uid, dev)
	var all []verify.Commitment
	for rows.Next() {
		var c verify.Commitment
		var ns int64
		rows.Scan(&c.Head, &ns)
		c.ReceivedAt = time.Unix(0, ns)
		all = append(all, c)
	}
	rows.Close()
	windows := [][2]time.Time{
		{t0, t0.Add(2 * time.Hour)},
		{t0.Add(20 * time.Minute), t0.Add(50 * time.Minute)},
		{t0.Add(-72 * time.Hour), t0.Add(72 * time.Hour)},
		{t0.Add(time.Hour), t0.Add(time.Hour + time.Minute)},
	}
	for _, links := range [][]chain.Link{a.links, a.links[:30]} {
		for _, w := range windows {
			q := verify.Request{Project: "cs2", From: w[0], To: w[1], Prev: chain.Genesis, Links: links, Commitments: all}
			want := verify.Verify(q)
			cs, err := e.s.commitmentsFor(uid, dev, w[0], w[1], links)
			if err != nil {
				t.Fatal(err)
			}
			if len(cs) >= len(all) {
				t.Errorf("read %d of %d commitments", len(cs), len(all))
			}
			q.Commitments = cs
			got := verify.Verify(q)
			if !reflect.DeepEqual(want, got) {
				t.Errorf("window %v: results differ\nall:      %+v\nwindowed: %+v", w, want, got)
			}
		}
	}
	// out-of-range client times don't break the query
	if _, err := e.s.commitmentsFor(uid, dev, time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), a.links[:5]); err != nil {
		t.Fatal(err)
	}
}

func TestSyncCapsAndRateLimit(t *testing.T) {
	e := newEnv(t)
	tok := e.user("rowan")
	a := e.agent(tok)
	a.add(event.Event{Time: t0, Kind: event.Prompt, Project: "p0"})
	now := t0.Add(10 * time.Minute)
	var mins []SyncMinute
	for i := 0; i < MaxSyncProjects+10; i++ {
		mins = append(mins, SyncMinute{Project: fmt.Sprintf("p%d", i), Minute: now.Add(-time.Minute).Unix(), Seconds: 10})
	}
	if m := a.sync(now, mins...); m["accepted"] != MaxSyncProjects || m["rejected"] != 10 {
		t.Fatal(m)
	}
	var n int
	e.s.DB.QueryRow(`SELECT COUNT(DISTINCT project) FROM minutes`).Scan(&n)
	if n != MaxSyncProjects {
		t.Fatal(n)
	}
	for i := 1; i < SyncBurst; i++ {
		a.sync(now)
	}
	body := SyncRequest{Device: a.dev, Head: a.head}
	if c, _ := e.call("POST", "/api/v1/sync", tok, body); c != 429 {
		t.Fatalf("burst: %d", c)
	}
	other := e.agent(tok)
	other.dev = "device-0002"
	other.add(event.Event{Time: t0, Kind: event.Prompt, Project: "p0"})
	other.sync(now) // per device
	e.at(now.Add(SyncRefill))
	if c, _ := e.call("POST", "/api/v1/sync", tok, body); c != 200 {
		t.Fatalf("refill: %d", c)
	}
	if c, _ := e.call("POST", "/api/v1/sync", tok, body); c != 429 {
		t.Fatalf("one token per refill: %d", c)
	}
}

func TestLimiterStatePruned(t *testing.T) {
	e := newEnv(t)
	for i := int64(0); i < 100; i++ {
		e.s.allowSubmit(i)
		e.s.allowSync(i, "device-x")
	}
	e.at(t0.Add(10 * time.Minute))
	e.s.allowSubmit(1000)
	e.s.allowSync(1000, "device-x")
	if len(e.s.recent) != 1 || len(e.s.syncBuckets) != 1 {
		t.Fatalf("%d %d", len(e.s.recent), len(e.s.syncBuckets))
	}
	var h hub
	ch := h.subscribe(7)
	h.publish(7)
	h.unsubscribe(7, ch)
	h.publish(8) // no viewers: nothing created
	if len(h.subs) != 0 || len(h.gen) != 0 {
		t.Fatalf("empty viewer maps kept: %v %v", h.subs, h.gen)
	}
}

func TestLiveStreamsPerIP(t *testing.T) {
	e := newEnv(t)
	e.user("rowan")
	e.s.MaxLiveStreamsPerIP = 2
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := func(xff string) *http.Response {
		req, _ := http.NewRequestWithContext(ctx, "GET", e.ts.URL+"/api/v1/users/rowan/live", nil)
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// Without TrustProxy, the test server's loopback address looks like a shared proxy: no cap.
	for i := 0; i < 3; i++ {
		r := open("")
		defer r.Body.Close()
		if r.StatusCode != 200 {
			t.Fatalf("loopback stream %d capped: %d", i, r.StatusCode)
		}
	}
	e.s.TrustProxy = true
	r1, r2 := open("198.51.100.20"), open("198.51.100.20")
	defer r1.Body.Close()
	defer r2.Body.Close()
	r3 := open("198.51.100.20")
	r3.Body.Close()
	if r1.StatusCode != 200 || r2.StatusCode != 200 || r3.StatusCode != 429 {
		t.Fatal(r1.StatusCode, r2.StatusCode, r3.StatusCode)
	}
	r4 := open("203.0.113.9, 198.51.100.7")
	defer r4.Body.Close()
	if r4.StatusCode != 200 {
		t.Fatal(r4.StatusCode)
	}
	if ip := e.s.clientIP(&http.Request{RemoteAddr: "10.0.0.1:5", Header: http.Header{"X-Forwarded-For": {"1.1.1.1, 2.2.2.2"}}}); ip != "2.2.2.2" {
		t.Fatal(ip)
	}
}

// One stats computation per update is shared by every viewer of a profile, and updates are
// computed at most once per LiveDebounce.
func TestLivePayloadShared(t *testing.T) {
	e := newEnv(t)
	tok := e.user("rowan")
	u, _ := e.s.lookup("rowan")
	e.s.LiveDebounce = 300 * time.Millisecond
	var chans []chan struct{}
	for i := 0; i < 10; i++ {
		chans = append(chans, e.s.hub.subscribe(u.ID))
	}
	stop, _ := e.s.liveStopCh()
	first, _ := e.s.livePayload(context.Background(), stop, u)
	a := e.agent(tok)
	a.add(event.Event{Time: t0, Kind: event.Prompt, Project: "cs2"})
	now := t0.Add(5 * time.Minute)
	a.sync(now, SyncMinute{Project: "cs2", Minute: now.Add(-time.Minute).Unix(), Seconds: 20})
	start := time.Now()
	out := make([][]byte, len(chans))
	var wg sync.WaitGroup
	for i := range chans {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-chans[i]
			out[i], _ = e.s.livePayload(context.Background(), stop, u)
		}(i)
	}
	wg.Wait()
	if time.Since(start) < 200*time.Millisecond {
		t.Fatal("not debounced")
	}
	for i := range out {
		if len(out[i]) == 0 || &out[i][0] != &out[0][0] {
			t.Fatal("viewers did not share one computation")
		}
	}
	if bytes.Equal(first, out[0]) || !strings.Contains(string(out[0]), `"today_seconds":20`) {
		t.Fatalf("%s -> %s", first, out[0])
	}
	for _, ch := range chans {
		e.s.liveUnsubscribe(u.ID, ch)
	}
	if len(e.s.liveCache) != 0 {
		t.Fatal("cache kept after last viewer left")
	}
}

// Two first logins can pick the same free handle; the second insert retries with a suffix.
func TestOAuthConcurrentFirstLoginHandle(t *testing.T) {
	e := newEnv(t)
	e.withOAuth(provider(t, "U77", "rowan"), "sec")
	e.s.beforeOAuthInsert = func(h string) {
		if h == "rowan" {
			e.s.CreateUser("rowan", false) // the other login wins the race
		}
	}
	if code, page := e.browserLogin(); code != 200 || !strings.Contains(page, "Signed in as rowan-2") {
		t.Fatalf("%d %s", code, page)
	}
	// the same provider account racing itself gets its existing account back
	e2 := newEnv(t)
	e2.withOAuth(provider(t, "U88", "sam"), "sec")
	e2.s.beforeOAuthInsert = func(h string) {
		e2.s.DB.Exec(`INSERT INTO users(handle, token_sha, created, oauth_sub) VALUES('sam', 'x', 0, 'U88')`)
	}
	code, page := e2.browserLogin()
	m := tokRe.FindStringSubmatch(page)
	if code != 200 || m == nil || !strings.Contains(page, "Signed in as sam<") {
		t.Fatalf("%d %s", code, page)
	}
	if c, _ := e2.call("POST", "/api/v1/me", m[1], map[string]bool{"public": true}); c != 200 {
		t.Fatal("token not issued to the existing account")
	}
}

func TestCheckPublicURL(t *testing.T) {
	for u, ok := range map[string]bool{
		"https://vibetime.example": true, "https://vibetime.example/base": true, "http://localhost:8080": true,
		"http://127.0.0.1:8080": true, "http://[::1]:8080": true,
		"": false, "vibetime.example": false, "http://vibetime.example": false, "/relative": false,
		"https://": false, "ftp://x.example": false, "https://x.example/?a=1": false,
	} {
		if err := CheckPublicURL(u); (err == nil) != ok {
			t.Errorf("%q: %v", u, err)
		}
	}
}

func TestWebhookSigned(t *testing.T) {
	type hit struct {
		sig  string
		body []byte
	}
	hits := make(chan hit, 4)
	recv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		hits <- hit{r.Header.Get(WebhookSignatureHeader), b}
	}))
	defer recv.Close()
	e := newEnv(t)
	e.s.Webhook = recv.URL
	a := e.agent(e.user("rowan"))
	a.session("cs2", "")
	a.submit("cs2")
	if h := <-hits; h.sig != "" {
		t.Fatal("signed without a secret")
	}
	e.s.WebhookSecret = "whsec"
	a.submit("cs2")
	h := <-hits
	var ts int64
	var v1 string
	if _, err := fmt.Sscanf(strings.Replace(h.sig, ",v1=", " ", 1), "t=%d %s", &ts, &v1); err != nil {
		t.Fatalf("%q: %v", h.sig, err)
	}
	mac := hmac.New(sha256.New, []byte("whsec"))
	fmt.Fprintf(mac, "%d.%s", ts, h.body)
	if ts != e.s.Now().Unix() || v1 != hex.EncodeToString(mac.Sum(nil)) || SignWebhook("whsec", ts, h.body) != h.sig {
		t.Fatalf("bad signature %q", h.sig)
	}
}
