// Package client sends events to the local agent, spooling to disk when it is unreachable
// so hooks never block or fail the harness.
//
// Several hook processes can run at once (parallel tool calls, two harnesses), so every
// read-modify-write of the spool happens under an exclusive lock on a sibling .lock file,
// appends use O_APPEND, and rewrites go through a uniquely named temp file.
package client

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/IzieStratt/vibetime/internal/event"
)

// MaxSpoolAge is how old a spooled event may be before it is dropped instead of re-sent. The
// agent refuses events older than its api.DefaultMaxSkew, so keeping them longer only grows the
// spool. It must not exceed api.DefaultMaxSkew (checked by a test in internal/api).
const MaxSpoolAge = 90 * time.Second

// Spool caps: past either, the oldest lines are dropped.
const (
	MaxSpoolLines = 10_000
	MaxSpoolBytes = 4 << 20
)

// lockWait bounds how long a hook waits for another hook holding the spool lock.
const lockWait = 2 * time.Second

type Client struct {
	BaseURL string
	Spool   string // path of JSONL spool file
	HTTP    *http.Client
	Now     func() time.Time // nil = time.Now
}

func New(base, spool string) *Client {
	return &Client{BaseURL: base, Spool: spool, HTTP: &http.Client{Timeout: 500 * time.Millisecond}}
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) post(evs []event.Event) error {
	b, _ := json.Marshal(evs)
	r, err := c.HTTP.Post(c.BaseURL+"/v1/events", "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer r.Body.Close()
	io.Copy(io.Discard, io.LimitReader(r.Body, 1<<16))
	if r.StatusCode >= 500 {
		return fmt.Errorf("agent status %d", r.StatusCode)
	}
	// 4xx means the body itself was unusable; the agent skips invalid events individually and
	// answers 202 for the rest, so dropping here is correct.
	return nil
}

// Send flushes any spooled events then sends evs; on failure everything still fresh is spooled.
func (c *Client) Send(evs []event.Event) error {
	unlock, err := c.lock()
	if err != nil {
		// Another hook has held the lock for too long (or locking is impossible here): send our
		// own events and, failing that, append them without touching the rest of the spool.
		if len(evs) == 0 {
			return nil
		}
		if c.post(evs) == nil {
			return nil
		}
		return c.appendSpool(evs)
	}
	defer unlock()
	spooled, dirty := c.readSpool()
	all := append(spooled, evs...)
	if len(all) == 0 {
		if dirty {
			os.Remove(c.Spool)
		}
		return nil
	}
	if err := c.post(all); err != nil {
		if dirty {
			return c.writeSpool(all)
		}
		return c.appendSpool(evs)
	}
	os.Remove(c.Spool)
	return nil
}

// lock takes the exclusive spool lock, waiting up to lockWait.
func (c *Client) lock() (func(), error) {
	f, err := os.OpenFile(c.Spool+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	for {
		err = lockFile(f)
		if err == nil {
			return func() { unlockFile(f); f.Close() }, nil
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("spool lock: %w", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// readSpool returns the spooled events that are still worth sending. dirty reports that the
// file holds lines that were dropped (stale, corrupt or over the caps), so it should be rewritten
// rather than appended to.
func (c *Client) readSpool() (out []event.Event, dirty bool) {
	f, err := os.Open(c.Spool)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > MaxSpoolBytes {
		// Keep only the newest MaxSpoolBytes; the first (partial) line after the seek is skipped.
		f.Seek(st.Size()-MaxSpoolBytes, io.SeekStart)
		dirty = true
	}
	cutoff := c.now().Add(-MaxSpoolAge)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	first := dirty
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		var e event.Event
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Time.Before(cutoff) {
			dirty = true
			continue
		}
		out = append(out, e)
	}
	if sc.Err() != nil {
		dirty = true
	}
	if len(out) > MaxSpoolLines {
		out = out[len(out)-MaxSpoolLines:]
		dirty = true
	}
	return out, dirty
}

func encode(evs []event.Event) []byte {
	if len(evs) > MaxSpoolLines {
		evs = evs[len(evs)-MaxSpoolLines:]
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range evs {
		enc.Encode(e)
	}
	b := buf.Bytes()
	for len(b) > MaxSpoolBytes {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return nil
		}
		b = b[i+1:]
	}
	return b
}

// appendSpool adds evs to the end of the spool in a single O_APPEND write.
func (c *Client) appendSpool(evs []event.Event) error {
	f, err := os.OpenFile(c.Spool, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(encode(evs)); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// writeSpool replaces the spool with evs via a uniquely named temp file. Callers hold the lock.
func (c *Client) writeSpool(evs []event.Event) error {
	f, err := os.CreateTemp(filepath.Dir(c.Spool), filepath.Base(c.Spool)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(encode(evs)); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, c.Spool); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
