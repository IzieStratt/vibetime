// Package gitev fetches third-party git evidence. Commit author dates are forgeable, so we
// use GitHub's repository activity feed, whose push timestamps GitHub records itself.
package gitev

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/IzieStratt/vibetime/internal/verify"
)

type GitHub struct {
	BaseURL string // default https://api.github.com
	Token   string // optional, raises rate limits
	HTTP    *http.Client
	// Deadline bounds the whole fetch for one submission (default DefaultDeadline).
	Deadline time.Duration
	// MaxCompares bounds the per-push compare calls (default DefaultMaxCompares).
	MaxCompares int
}

// DefaultDeadline and DefaultMaxCompares bound the GitHub work done inside one request.
const (
	DefaultDeadline    = 20 * time.Second
	DefaultMaxCompares = 50
)

// ErrTruncated is returned (wrapped) with partial results when the deadline or the compare
// cap cut the fetch short: the commits returned are real, but some may be missing or carry no
// line counts.
var ErrTruncated = errors.New("github evidence truncated")

var (
	ErrUnsupported = errors.New("only github.com repositories are supported")
	ErrBadRepo     = errors.New("invalid repository name")
	nameRe         = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// MaxPages bounds how many 100-item activity pages are read per submission.
const MaxPages = 10

func (g *GitHub) get(ctx context.Context, path string, v any) error {
	base := g.BaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, "GET", base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	c := g.HTTP
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	r, err := c.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return fmt.Errorf("github %s: %d", path, r.StatusCode)
	}
	return json.NewDecoder(r.Body).Decode(v)
}

// Commits returns pushes to repo ("github.com/owner/name") between from and to.
func (g *GitHub) Commits(repo string, from, to time.Time) ([]verify.Commit, error) {
	return g.CommitsContext(context.Background(), repo, from, to)
}

// CommitsContext is Commits bounded by ctx and by g.Deadline overall. When the deadline or
// the compare cap cuts it short it returns what it has with an error wrapping ErrTruncated.
func (g *GitHub) CommitsContext(ctx context.Context, repo string, from, to time.Time) ([]verify.Commit, error) {
	parts := strings.Split(repo, "/")
	if len(parts) != 3 || parts[0] != "github.com" {
		return nil, ErrUnsupported
	}
	// The repo is user-supplied and goes into an authenticated API path: allow only real names.
	if !nameRe.MatchString(parts[1]) || !nameRe.MatchString(parts[2]) || parts[1] == ".." || parts[2] == ".." {
		return nil, ErrBadRepo
	}
	d := g.Deadline
	if d <= 0 {
		d = DefaultDeadline
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	maxCmp := g.MaxCompares
	if maxCmp <= 0 {
		maxCmp = DefaultMaxCompares
	}
	var truncated []string
	var acts []activity
	// Activity is newest first: page until we pass the start of the window.
	for page := 1; page <= MaxPages; page++ {
		var batch []activity
		if err := g.get(ctx, fmt.Sprintf("/repos/%s/%s/activity?per_page=100&page=%d", parts[1], parts[2], page), &batch); err != nil {
			if page == 1 {
				return nil, err
			}
			truncated = append(truncated, fmt.Sprintf("activity stopped at page %d: %v", page, err))
			break
		}
		acts = append(acts, batch...)
		if len(batch) < 100 || batch[len(batch)-1].Timestamp.Before(from) {
			break
		}
	}
	out := []verify.Commit{}
	compares, skipped := 0, 0
	for _, a := range acts {
		if a.Timestamp.Before(from) || a.Timestamp.After(to) {
			continue
		}
		if a.Type != "push" && a.Type != "force_push" && a.Type != "branch_creation" {
			continue
		}
		c := verify.Commit{SHA: a.After, PushedAt: a.Timestamp}
		if a.Before != "" && strings.Trim(a.Before, "0") != "" {
			if compares >= maxCmp || ctx.Err() != nil {
				skipped++
			} else {
				compares++
				var cmp struct {
					Files []struct{ Additions, Deletions int } `json:"files"`
				}
				err := g.get(ctx, fmt.Sprintf("/repos/%s/%s/compare/%s...%s", parts[1], parts[2], a.Before, a.After), &cmp)
				switch {
				case err == nil:
					for _, f := range cmp.Files {
						c.Additions += f.Additions
						c.Deletions += f.Deletions
					}
				case ctx.Err() != nil:
					skipped++
				}
				// other compare errors (e.g. a force push's base is gone) leave counts at 0, as before
			}
		}
		out = append(out, c)
	}
	if skipped > 0 {
		truncated = append(truncated, fmt.Sprintf("line counts missing for %d pushes (limit %d compares, deadline %v)", skipped, maxCmp, d))
	}
	if len(truncated) > 0 {
		return out, fmt.Errorf("%w: %s", ErrTruncated, strings.Join(truncated, "; "))
	}
	return out, nil
}

type activity struct {
	Before    string    `json:"before"`
	After     string    `json:"after"`
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"activity_type"`
}
