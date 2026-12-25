package server

import "time"

// MaxSyncProjects is how many distinct projects one sync may report; minutes for more are
// rejected.
const MaxSyncProjects = 50

// MaxSyncMinutes is how many minute rows one sync may report (50 projects x the sync window).
const MaxSyncMinutes = 1000

// SyncBurst syncs are allowed at once per device, then one per SyncRefill. The agent syncs
// once a minute.
const (
	SyncBurst  = 5
	SyncRefill = 20 * time.Second
)

type syncKey struct {
	uid    int64
	device string
}

type bucket struct {
	tokens float64
	at     time.Time
}

// allowSync is a per-device token bucket.
func (s *Server) allowSync(uid int64, device string) bool {
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	now := s.Now()
	s.sweepLocked(now)
	if s.syncBuckets == nil {
		s.syncBuckets = map[syncKey]*bucket{}
	}
	k := syncKey{uid, device}
	b := s.syncBuckets[k]
	if b == nil {
		b = &bucket{tokens: SyncBurst, at: now}
		s.syncBuckets[k] = b
	}
	if el := now.Sub(b.at); el > 0 {
		b.tokens = min(SyncBurst, b.tokens+float64(el)/float64(SyncRefill))
	}
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// sweepLocked drops rate-limit state that no longer limits anyone, at most once a minute,
// so the maps don't grow with every user and device ever seen. Callers hold rlMu.
func (s *Server) sweepLocked(now time.Time) {
	if d := now.Sub(s.rlSwept); d >= 0 && d < time.Minute {
		return
	}
	s.rlSwept = now
	for uid, ts := range s.recent {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= time.Minute {
			delete(s.recent, uid)
		}
	}
	full := time.Duration(SyncBurst) * SyncRefill
	for k, b := range s.syncBuckets {
		if now.Sub(b.at) >= full {
			delete(s.syncBuckets, k)
		}
	}
}

// acquireSubmit takes one of SubmitConcurrency slots without waiting.
func (s *Server) acquireSubmit() (release func(), ok bool) {
	s.submitOnce.Do(func() {
		n := s.SubmitConcurrency
		if n <= 0 {
			n = 4
		}
		s.submitSem = make(chan struct{}, n)
	})
	select {
	case s.submitSem <- struct{}{}:
		return func() { <-s.submitSem }, true
	default:
		return nil, false
	}
}
