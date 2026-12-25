// Package substance scores how substantive a prompt is, ported from Tally's text features.
//
// Relevance is the share (per mille) of a prompt's distinct tokens that already appear in the
// project's own files: "fix the retry loop in syncer.Flush" scores high, "continue" scores 0.
// Everything is computed locally; only the number is recorded, never the text.
package substance

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// TrivialChars and TrivialRelevance match Tally's ruleset: a shorter or less relevant
	// prompt is "try again"-grade and earns only a small attention allowance.
	TrivialChars     = 20
	TrivialRelevance = 150
	// SubstantiveRelevance is the bar for think-time credit before a prompt.
	SubstantiveRelevance = 500

	// MinTokens is how many distinct tokens a prompt needs before its relevance means
	// anything; with fewer, Score reports it as unknown.
	MinTokens = 3

	vocabMax    = 50000
	maxFiles    = 300
	maxFileSize = 64 << 10
)

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields("the and for that this with you are not but have was can all any its from they will would there their what about which when make like just into than then them these some could other only also been") {
		stop[w] = true
	}
}

// unspaced reports whether r belongs to a script written without spaces between words (Chinese,
// Japanese, Thai, ...). Such runs can't be split into words here, so they never become tokens;
// they do separate the words around them ("syncerのバグ" still yields "syncer").
func unspaced(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao,
		unicode.Khmer, unicode.Myanmar, unicode.Tibetan) || r == 'ー' // katakana prolonged sound mark is Common
}

// Tokens lowercases text and returns runs of letters, digits, marks and '_' that are at least
// 3 characters long, do not start with a digit and are not stopwords. Any script counts
// ("naïve", "функция"), except scripts written without spaces, which are skipped.
func Tokens(text string) []string {
	var out []string
	for _, run := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return unspaced(r) || !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || r == '_')
	}) {
		run = strings.TrimLeftFunc(run, func(r rune) bool { return unicode.IsDigit(r) || unicode.IsMark(r) })
		if utf8.RuneCountInString(run) >= 3 && !stop[run] {
			out = append(out, run)
		}
	}
	return out
}

// Vocab is a set of tokens.
type Vocab map[string]struct{}

// Add inserts the tokens of text, stopping at the size cap.
func (v Vocab) Add(text string) {
	for _, t := range Tokens(text) {
		if len(v) >= vocabMax {
			return
		}
		v[t] = struct{}{}
	}
}

// Relevance returns 0..1000: the per-mille of distinct prompt tokens found in v.
func Relevance(prompt string, v Vocab) int {
	r, _ := relevance(prompt, v)
	return r
}

// Score is Relevance, or nil (unknown) when v is nil or the prompt has fewer than MinTokens
// distinct tokens: a prompt that is mostly in a script without spaces, or a couple of words,
// can't be judged by vocabulary, so only its length should decide.
func Score(prompt string, v Vocab) *int {
	if v == nil {
		return nil
	}
	r, n := relevance(prompt, v)
	if n < MinTokens {
		return nil
	}
	return &r
}

// relevance returns the per-mille score and the number of distinct tokens it rests on.
func relevance(prompt string, v Vocab) (int, int) {
	seen := map[string]bool{}
	hit := 0
	for _, t := range Tokens(prompt) {
		if seen[t] {
			continue
		}
		seen[t] = true
		if _, ok := v[t]; ok {
			hit++
		}
	}
	if len(seen) == 0 {
		return 0, 0
	}
	return 1000 * hit / len(seen), len(seen)
}

// Trivial reports whether a prompt of n characters with the given relevance is "try again"-grade.
// rel < 0 means relevance is unknown, so only length decides.
func Trivial(n, rel int) bool {
	return n < TrivialChars || (rel >= 0 && rel < TrivialRelevance)
}

// ProjectVocab builds a vocabulary from the most recently modified tracked text files under
// cwd, within budget. It returns nil when cwd is not a git repo or nothing could be read.
func ProjectVocab(cwd string, budget time.Duration) Vocab {
	if cwd == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", cwd, "ls-files", "-z").Output()
	if err != nil {
		return nil
	}
	return vocabFrom(ctx, cwd, out)
}

// vocabFrom reads the files in list (NUL-separated, relative to cwd). It returns nil when ctx
// ends before the scan finishes: a partial vocabulary would understate relevance, and unknown
// is better than wrong.
func vocabFrom(ctx context.Context, cwd string, list []byte) Vocab {
	type f struct {
		path string
		mod  time.Time
	}
	var files []f
	for _, p := range bytes.Split(list, []byte{0}) {
		if ctx.Err() != nil {
			return nil
		}
		if len(p) == 0 {
			continue
		}
		full := filepath.Join(cwd, string(p))
		if st, err := os.Stat(full); err == nil && st.Mode().IsRegular() && st.Size() <= maxFileSize {
			files = append(files, f{full, st.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	v := Vocab{}
	for i, fl := range files {
		if ctx.Err() != nil {
			return nil
		}
		if i >= maxFiles || len(v) >= vocabMax {
			break
		}
		b, err := os.ReadFile(fl.path)
		if err != nil || bytes.IndexByte(b, 0) >= 0 {
			continue // unreadable or binary
		}
		v.Add(string(b))
		v.Add(filepath.ToSlash(strings.TrimPrefix(fl.path, cwd))) // file names count as vocabulary
	}
	if len(v) == 0 {
		return nil
	}
	return v
}
