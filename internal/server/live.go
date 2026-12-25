package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// liveEntry caches one profile's live stats payload so every viewer shares a computation.
type liveEntry struct {
	mu      sync.Mutex
	gen     uint64
	payload []byte
	at      time.Time // wall clock of the last computation (debounce)
}

// livePayload returns the profile's stats as JSON for the hub's current generation, computing
// them at most once per generation and at most once per LiveDebounce, however many viewers
// ask. It returns false if ctx or stop ends while waiting.
func (s *Server) livePayload(ctx context.Context, stop <-chan struct{}, u user) ([]byte, bool) {
	s.liveMu.Lock()
	if s.liveCache == nil {
		s.liveCache = map[int64]*liveEntry{}
	}
	e := s.liveCache[u.ID]
	if e == nil {
		e = &liveEntry{}
		s.liveCache[u.ID] = e
	}
	s.liveMu.Unlock()
	for {
		gen := s.hub.generation(u.ID)
		e.mu.Lock()
		if e.payload != nil && e.gen == gen {
			b := e.payload
			e.mu.Unlock()
			return b, true
		}
		if wait := time.Until(e.at.Add(s.LiveDebounce)); e.payload != nil && wait > 0 {
			e.mu.Unlock()
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, false
			case <-stop:
				t.Stop()
				return nil, false
			case <-t.C:
			}
			continue
		}
		// Computed while holding e.mu: other viewers wait here and then reuse the result.
		st, err := s.UserStats(u)
		if err != nil {
			e.mu.Unlock()
			return nil, false
		}
		b, _ := json.Marshal(st)
		e.gen, e.payload, e.at = gen, b, time.Now()
		e.mu.Unlock()
		return b, true
	}
}

// liveUnsubscribe drops a viewer and, with the profile's last viewer, its cached payload.
func (s *Server) liveUnsubscribe(id int64, ch chan struct{}) {
	s.hub.unsubscribe(id, ch)
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.hub.viewers(id) == 0 {
		delete(s.liveCache, id)
	}
}

// liveStopCh returns the channel closed by CloseLive, and false once it is closed.
func (s *Server) liveStopCh() (<-chan struct{}, bool) {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveStop == nil {
		s.liveStop = make(chan struct{})
	}
	return s.liveStop, !s.liveClosed
}

// CloseLive ends every open live (SSE) stream and refuses new ones. Register it with
// http.Server.RegisterOnShutdown so Shutdown doesn't wait on streams that never finish.
func (s *Server) CloseLive() {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveStop == nil {
		s.liveStop = make(chan struct{})
	}
	if !s.liveClosed {
		s.liveClosed = true
		close(s.liveStop)
	}
}

// clientIP is the request's remote address, or the last X-Forwarded-For hop with TrustProxy.
func (s *Server) clientIP(r *http.Request) string {
	if s.TrustProxy {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				return ip
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// capsIP says whether the per-address stream cap applies to ip. Without TrustProxy, a
// loopback or private address is most likely a reverse proxy that every viewer shares, so
// capping it would lock everyone out after a few viewers.
func (s *Server) capsIP(ip string) bool {
	if s.MaxLiveStreamsPerIP <= 0 {
		return false
	}
	if !s.TrustProxy {
		if a := net.ParseIP(ip); a != nil && (a.IsLoopback() || a.IsPrivate()) {
			return false
		}
	}
	return true
}

func (s *Server) liveAcquireIP(ip string) bool {
	if !s.capsIP(ip) {
		return true
	}
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveIPs == nil {
		s.liveIPs = map[string]int{}
	}
	if s.liveIPs[ip] >= s.MaxLiveStreamsPerIP {
		return false
	}
	s.liveIPs[ip]++
	return true
}

func (s *Server) liveReleaseIP(ip string) {
	if !s.capsIP(ip) {
		return
	}
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveIPs[ip]--; s.liveIPs[ip] <= 0 {
		delete(s.liveIPs, ip)
	}
}
