// Package store persists the local event chain in SQLite.
//
// Prompt text is kept out of the chained body. The body stores the redacted event (hashes and
// length only), which is exactly what the chain commits to, and the text itself lives in a
// separate prompt_enc column encrypted with AES-GCM under a 0600 key file next to the database.
// The chain hash is bound in as associated data, so a ciphertext cannot be moved to another row.
// Scrub removes the text of old events without touching anything the chain commits to.
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/IzieStratt/vibetime/internal/chain"
	"github.com/IzieStratt/vibetime/internal/event"
	_ "modernc.org/sqlite"
)

// KeyFile is the name of the prompt encryption key, stored in the same directory as the database.
const KeyFile = "prompt.key"

type Store struct {
	mu   sync.Mutex
	db   *sql.DB
	head string
	aead cipher.AEAD // seals prompt text at rest
}

func Open(path string) (*Store, error) {
	// Create the parent directory if it is missing: otherwise a fresh install running
	// `vibetime status` (its first command) before `serve` dies with SQLite error 14
	// (unable to open database file). An in-memory DSN has no directory to make.
	memory := strings.HasPrefix(path, ":memory:") || strings.HasPrefix(path, "file::memory:")
	dir := filepath.Dir(path)
	if dir != "" && dir != "." && !memory {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	// WAL + busy_timeout lets a reader (e.g. `vibetime submit` or tests) coexist with the
	// running agent's writer; without WAL, Windows file-locking blocks the second opener.
	// busy_timeout comes first: switching to WAL takes a lock, and two fresh openers racing on
	// it would otherwise fail at once with SQLITE_BUSY.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := retryBusy(func() error { return migrate(db) }); err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, head: chain.Genesis}
	var key []byte
	err = retryBusy(func() (e error) { key, e = keyFor(db, dir, memory); return })
	if err != nil {
		db.Close()
		return nil, err
	}
	if s.aead, err = newAEAD(key); err != nil {
		db.Close()
		return nil, err
	}
	if err := retryBusy(func() error {
		return db.QueryRow(`SELECT hash FROM events ORDER BY id DESC LIMIT 1`).Scan(&s.head)
	}); err != nil && err != sql.ErrNoRows {
		db.Close()
		return nil, err
	}
	return s, nil
}

// retryBusy runs f again while SQLite reports the database as locked, for up to 10 seconds.
// Switching a fresh database to WAL needs an exclusive lock, and on Windows SQLite can return
// SQLITE_BUSY for it straight away without waiting out busy_timeout.
func retryBusy(f func() error) error {
	deadline := time.Now().Add(10 * time.Second)
	for wait := 10 * time.Millisecond; ; wait = min(wait*2, 250*time.Millisecond) {
		err := f()
		if err == nil || !isBusy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(wait + time.Duration(mrand.Int64N(int64(wait))))
	}
}

func isBusy(err error) bool {
	m := err.Error()
	return strings.Contains(m, "SQLITE_BUSY") || strings.Contains(m, "database is locked")
}

// migrate creates the schema. Two processes can open a fresh database at once (the agent and a
// CLI command), so a column that appears between the check and the ALTER is not an error.
func migrate(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		ts INTEGER NOT NULL,
		body TEXT NOT NULL,
		hash TEXT NOT NULL)`); err != nil {
		return err
	}
	var hasEnc int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('events') WHERE name = 'prompt_enc'`).Scan(&hasEnc); err != nil {
		return err
	}
	if hasEnc == 0 {
		if _, err := db.Exec(`ALTER TABLE events ADD COLUMN prompt_enc BLOB`); err != nil && !strings.Contains(err.Error(), "duplicate column name") {
			return err
		}
	}
	return nil
}

// keyFor returns the 32-byte prompt key: the file in dir, created with mode 0600 if missing. An
// in-memory database gets a throwaway key.
//
// The key is written to a temp file, synced, and then hard-linked into place, so a crash or a
// racing opener never sees a short key file and two openers can never end up with different
// keys. A 0-byte key file (left by older versions that crashed mid-write) is replaced when no
// prompt text has been encrypted yet; with encrypted text present it is an error, because a new
// key could not read it.
func keyFor(db *sql.DB, dir string, memory bool) ([]byte, error) {
	k := make([]byte, 32)
	if memory {
		_, err := rand.Read(k)
		return k, err
	}
	p := filepath.Join(dir, KeyFile)
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, err := os.ReadFile(p)
		switch {
		case err == nil && len(b) == 32:
			return b, nil
		case err == nil && len(b) == 0:
			// A brand-new file may still be being written by an opener on a filesystem without
			// hard links; only an old empty file is a leftover.
			if st, serr := os.Stat(p); serr == nil && time.Since(st.ModTime()) < 2*time.Second && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE prompt_enc IS NOT NULL`).Scan(&n); err != nil {
				return nil, err
			}
			if n > 0 {
				return nil, fmt.Errorf("%s is empty but the database holds encrypted prompt text; restore the key file", p)
			}
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		case err == nil:
			return nil, fmt.Errorf("%s: want a 32-byte key, have %d bytes", p, len(b))
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		default:
			if _, err := rand.Read(k); err != nil {
				return nil, err
			}
			created, err := createKey(p, k)
			if err != nil {
				return nil, err
			}
			if created {
				return k, nil
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%s: could not create or read the key file", p)
		}
	}
}

// createKey atomically creates p holding k. It reports false if p already exists.
func createKey(p string, k []byte) (bool, error) {
	f, err := os.CreateTemp(filepath.Dir(p), KeyFile+".*.tmp")
	if err != nil {
		return false, err
	}
	tmp := f.Name() // CreateTemp makes it 0600
	defer os.Remove(tmp)
	if _, err := f.Write(k); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	// A hard link never replaces an existing file, so the first opener's key wins.
	err = os.Link(tmp, p)
	if err == nil {
		syncDir(filepath.Dir(p))
		return true, nil
	}
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	// Filesystems without hard links: fall back to an exclusive create of the final name and a
	// single full write, then sync. Not crash-proof, but racing openers still agree.
	g, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := g.Write(k); err != nil {
		g.Close()
		os.Remove(p)
		return false, err
	}
	if err := g.Sync(); err != nil {
		g.Close()
		return false, err
	}
	return true, g.Close()
}

// syncDir makes a new directory entry durable (a no-op where directories can't be opened).
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// seal encrypts text, binding it to the chain hash of its event.
func (s *Store) seal(hash, text string) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return s.aead.Seal(nonce, nonce, []byte(text), []byte(hash)), nil
}

// open decrypts a prompt blob for the event with the given hash.
func (s *Store) open(hash string, blob []byte) (string, error) {
	n := s.aead.NonceSize()
	if len(blob) < n {
		return "", errors.New("prompt blob too short")
	}
	pt, err := s.aead.Open(nil, blob[:n], blob[n:], []byte(hash))
	return string(pt), err
}

// restore puts the decrypted text back on e. A blob that will not decrypt leaves the text empty,
// which is harmless for verification: the chain commits to the stored hashes, not to the text.
func (s *Store) restore(e *event.Event, hash string, blob []byte) {
	if len(blob) == 0 {
		return
	}
	if pt, err := s.open(hash, blob); err == nil {
		e.PromptText = pt
	}
}

func (s *Store) Close() error { return s.db.Close() }

// Append validates, chains and stores an event, returning the new head.
func (s *Store) Append(e event.Event) (string, error) {
	if err := e.Validate(); err != nil {
		return "", err
	}
	e.Time = e.Time.UTC()
	e.Cwd = "" // transient: never chained, stored or uploaded
	s.mu.Lock()
	defer s.mu.Unlock()
	h, err := chain.Next(s.head, e)
	if err != nil {
		return "", err
	}
	var enc []byte
	if e.PromptText != "" {
		if enc, err = s.seal(h, e.PromptText); err != nil {
			return "", err
		}
	}
	b, _ := json.Marshal(e.Redacted())
	if _, err := s.db.Exec(`INSERT INTO events(ts, body, hash, prompt_enc) VALUES(?,?,?,?)`, e.Time.UnixNano(), string(b), h, enc); err != nil {
		return "", err
	}
	s.head = h
	return h, nil
}

func (s *Store) Head() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.head
}

// Links returns all chain links in insertion order. Prompt text is decrypted when present.
func (s *Store) Links() ([]chain.Link, error) {
	rows, err := s.db.Query(`SELECT body, hash, prompt_enc FROM events ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []chain.Link
	for rows.Next() {
		var body, h string
		var enc []byte
		if err := rows.Scan(&body, &h, &enc); err != nil {
			return nil, err
		}
		var e event.Event
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			return nil, err
		}
		s.restore(&e, h, enc)
		out = append(out, chain.Link{Event: e, Hash: h})
	}
	return out, rows.Err()
}

// Range returns events with from <= time < to. Prompt text is decrypted when present.
func (s *Store) Range(from, to time.Time) ([]event.Event, error) {
	rows, err := s.db.Query(`SELECT body, hash, prompt_enc FROM events WHERE ts >= ? AND ts < ? ORDER BY ts`, from.UnixNano(), to.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []event.Event
	for rows.Next() {
		var body, h string
		var enc []byte
		if err := rows.Scan(&body, &h, &enc); err != nil {
			return nil, err
		}
		var e event.Event
		if err := json.Unmarshal([]byte(body), &e); err != nil {
			return nil, err
		}
		s.restore(&e, h, enc)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Scrub deletes the stored prompt text of events older than before. For each such event it
// rewrites the body to its redacted form and drops the encrypted text. Before rewriting a row it
// recomputes that row's chain hash from the full event and refuses to touch a row that does not
// match, so scrubbing can never break verification; such rows are skipped and reported in the
// error after the others are scrubbed. It returns how many events were scrubbed.
//
// A cutoff before minScrubCutoff is refused as a no-op: such a time does not fit in the int64
// nanoseconds the store compares against and would wrap around to scrub everything. All rows
// are rewritten in one transaction, so a failure leaves the database as it was.
func (s *Store) Scrub(before time.Time) (int, error) {
	if before.Before(minScrubCutoff) || before.After(maxScrubCutoff) {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	type row struct {
		id   int64
		body string
		hash string
		enc  []byte
	}
	rows, err := tx.Query(`SELECT id, body, hash, prompt_enc FROM events
		WHERE ts < ? AND (prompt_enc IS NOT NULL OR instr(body, '"prompt_text"') > 0) ORDER BY id`, before.UnixNano())
	if err != nil {
		return 0, err
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.body, &r.hash, &r.enc); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	var mismatch error
	for _, r := range todo {
		var e event.Event
		if err := json.Unmarshal([]byte(r.body), &e); err != nil {
			return 0, err
		}
		s.restore(&e, r.hash, r.enc)
		// The stored hash must be reproducible from the full event; otherwise leave the row alone.
		prev := chain.Genesis
		err := tx.QueryRow(`SELECT hash FROM events WHERE id < ? ORDER BY id DESC LIMIT 1`, r.id).Scan(&prev)
		if err != nil && err != sql.ErrNoRows {
			return 0, err
		}
		h, err := chain.Next(prev, e)
		if err != nil {
			return 0, err
		}
		if h != r.hash {
			// Leave this row alone but keep scrubbing the others: one bad row must not keep
			// every later prompt on disk forever.
			if mismatch == nil {
				mismatch = fmt.Errorf("event %d does not match its chain hash; refusing to scrub it", r.id)
			}
			continue
		}
		b, _ := json.Marshal(e.Redacted())
		if _, err := tx.Exec(`UPDATE events SET body = ?, prompt_enc = NULL WHERE id = ?`, string(b), r.id); err != nil {
			return 0, err
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, mismatch
}

// Scrub cutoffs outside this range are ignored (see Scrub). time.UnixNano is only defined
// between 1678 and 2262.
var (
	minScrubCutoff = time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC)
	maxScrubCutoff = time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)
)

// DB exposes the handle for tests.
func (s *Store) DB() *sql.DB { return s.db }

// Count returns the number of events in the chain.
func (s *Store) Count() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&n)
	return n, err
}

// LinksFrom returns the chain hash preceding the first event at or after t, and every
// link from there to the end of the chain (in chain order).
func (s *Store) LinksFrom(t time.Time) (string, []chain.Link, error) {
	all, err := s.Links()
	if err != nil {
		return "", nil, err
	}
	prev := chain.Genesis
	for i, l := range all {
		if !l.Event.Time.Before(t) {
			return prev, all[i:], nil
		}
		prev = l.Hash
	}
	return prev, nil, nil
}
