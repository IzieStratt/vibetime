package substance

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestTokens(t *testing.T) {
	got := Tokens("The 12abc retry_loop, naïve Flush!")
	want := []string{"abc", "retry_loop", "naïve", "flush"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

func TestRelevance(t *testing.T) {
	v := Vocab{}
	v.Add("func Flush retries the syncer queue")
	if r := Relevance("fix syncer flush retries", v); r != 750 {
		t.Fatalf("relevance %d, want 750", r)
	}
	if r := Relevance("continue", v); r != 0 {
		t.Fatalf("relevance %d, want 0", r)
	}
	if r := Relevance("", v); r != 0 {
		t.Fatal(r)
	}
}

func TestTrivial(t *testing.T) {
	if !Trivial(19, 900) || !Trivial(200, 149) || Trivial(20, 150) {
		t.Fatal("boundaries")
	}
	if Trivial(200, -1) || !Trivial(5, -1) {
		t.Fatal("unknown relevance must fall back to length")
	}
}

// Non-ASCII words are words, not separators: a Russian or accented prompt about the project's
// code must not score 0 and be treated as "try again".
func TestTokensUnicode(t *testing.T) {
	eq := func(got, want []string) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range want {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}
	if got := Tokens("Исправь ФУНКЦИЮ flush в syncer"); !eq(got, []string{"исправь", "функцию", "flush", "syncer"}) {
		t.Errorf("russian: %v", got)
	}
	if got := Tokens("corrige la función réessayer"); !eq(got, []string{"corrige", "función", "réessayer"}) {
		t.Errorf("accented: %v", got)
	}
	// scripts without spaces are skipped but still separate the identifiers around them
	if got := Tokens("syncerのflushRetryを直してください"); !eq(got, []string{"syncer", "flushretry"}) {
		t.Errorf("japanese: %v", got)
	}
	if got := Tokens("このバグを直してください"); len(got) != 0 {
		t.Errorf("japanese only: %v", got)
	}
}

func TestScore(t *testing.T) {
	v := Vocab{}
	v.Add("// функция повторяет отправку очереди\nfunc Flush retries the syncer queue")
	if r := Score("функция flush повторяет отправку", v); r == nil || *r != 1000 {
		t.Errorf("russian prompt about the code: %v", r)
	}
	if r := Score("corrige la función flush del syncer queue", v); r == nil || *r < 150 {
		t.Errorf("spanish prompt naming the code: %v", r)
	}
	// too few tokens to judge: unknown, not 0
	for _, p := range []string{"このバグを直してください、お願いします", "continue", "fix syncer"} {
		if r := Score(p, v); r != nil {
			t.Errorf("%q: want unknown, got %d", p, *r)
		}
	}
	if Score("fix the syncer flush retries", nil) != nil {
		t.Error("nil vocab must be unknown")
	}
}

// A scan cut short by its budget returns no vocabulary rather than a partial one.
func TestVocabFromHonoursContext(t *testing.T) {
	dir := t.TempDir()
	var list []byte
	for _, n := range []string{"a.go", "b.go"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("func flushRetryQueue() {}"), 0o644); err != nil {
			t.Fatal(err)
		}
		list = append(append(list, n...), 0)
	}
	if v := vocabFrom(context.Background(), dir, list); v == nil {
		t.Fatal("live context: want a vocabulary")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v := vocabFrom(ctx, dir, list); v != nil {
		t.Fatalf("expired context: want nil, got %d tokens", len(v))
	}
}
