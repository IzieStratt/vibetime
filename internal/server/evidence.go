package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/IzieStratt/vibetime/internal/chain"
	"github.com/IzieStratt/vibetime/internal/verify"
)

// gitEvidenceContext is a GitEvidence that can stop when the request ends (gitev.GitHub).
type gitEvidenceContext interface {
	CommitsContext(ctx context.Context, repo string, from, to time.Time) ([]verify.Commit, error)
}

// headLookupChunk bounds the parameters of one head lookup query.
const headLookupChunk = 500

// clampNano is t in unix nanoseconds, clamped to int64 (t comes from the client).
func clampNano(t time.Time) int64 {
	switch {
	case t.Before(time.Unix(0, math.MinInt64)):
		return math.MinInt64
	case t.After(time.Unix(0, math.MaxInt64)):
		return math.MaxInt64
	}
	return t.UnixNano()
}

// commitmentsFor loads the commitments verify.Verify needs for a bundle, without reading the
// device's whole history. Verify uses commitments in two ways:
//   - chain gap: every commitment received in [From, To+AnchorSlack] whose head is not in the
//     bundle (counted per row), so all rows in that range are loaded;
//   - anchoring: link i is anchored at the earliest commitment of any bundle head at or after
//     position i, which only depends on the first time each bundle head was committed, so
//     that is looked up per head (commitments_head index).
//
// Any other row cannot change the result, so the verification is identical to passing them all.
func (s *Server) commitmentsFor(uid int64, device string, from, to time.Time, links []chain.Link) ([]verify.Commitment, error) {
	var cs []verify.Commitment
	rows, err := s.DB.Query(`SELECT head, received_at FROM commitments WHERE user_id = ? AND device = ? AND received_at BETWEEN ? AND ?`,
		uid, device, clampNano(from), clampNano(to.Add(verify.AnchorSlack)))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c verify.Commitment
		var ns int64
		if err := rows.Scan(&c.Head, &ns); err != nil {
			rows.Close()
			return nil, err
		}
		c.ReceivedAt = time.Unix(0, ns)
		cs = append(cs, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	seen := make(map[string]bool, len(links))
	heads := make([]string, 0, len(links))
	for _, l := range links {
		if !seen[l.Hash] {
			seen[l.Hash] = true
			heads = append(heads, l.Hash)
		}
	}
	sort.Strings(heads) // index order
	for len(heads) > 0 {
		n := min(len(heads), headLookupChunk)
		chunk := heads[:n]
		heads = heads[n:]
		args := make([]any, 0, n+2)
		args = append(args, uid, device)
		for _, h := range chunk {
			args = append(args, h)
		}
		rows, err := s.DB.Query(`SELECT head, MIN(received_at) FROM commitments WHERE user_id = ? AND device = ? AND head IN (?`+
			strings.Repeat(",?", n-1)+`) GROUP BY head`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c verify.Commitment
			var ns int64
			if err := rows.Scan(&c.Head, &ns); err != nil {
				rows.Close()
				return nil, err
			}
			c.ReceivedAt = time.Unix(0, ns)
			cs = append(cs, c)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return cs, nil
}

// WebhookSignatureHeader carries the webhook signature when a secret is configured.
const WebhookSignatureHeader = "X-Vibetime-Signature"

// SignWebhook returns the X-Vibetime-Signature value for body sent at unix time t:
// "t=<t>,v1=<hex HMAC-SHA256(secret, "<t>.<body>")>". Receivers recompute it over the raw
// body, compare in constant time, and reject old timestamps to stop replays.
func SignWebhook(secret string, t int64, body []byte) string {
	ts := strconv.FormatInt(t, 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts))
	m.Write([]byte("."))
	m.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(m.Sum(nil))
}
