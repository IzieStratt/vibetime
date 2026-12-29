package codexlog

import (
	"encoding/json"
	"strings"

	"github.com/IzieStratt/vibetime/internal/event"
)

// Parser reads one whole rollout file line by line, for importing past sessions. Older
// Codex versions logged prompts only as "user_message", so that is read here too.
type Parser struct {
	r    Reader
	s    session
	last event.Event // the last prompt, to count one logged in both shapes once
}

// Line returns the prompts and finished turns in one line.
func (p *Parser) Line(raw []byte) []event.Event {
	if p.r.prompts == nil {
		p.r.prompts = map[[32]byte]bool{}
	}
	evs := p.r.line(&p.s, raw)
	var old struct {
		entry
		Payload struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"payload"`
	}
	if json.Unmarshal(raw, &old) == nil && old.Type == "event_msg" && old.Payload.Type == "user_message" &&
		!p.s.skip && p.s.project != "" && strings.TrimSpace(old.Payload.Message) != "" {
		evs = append(evs, event.Event{Time: old.Time, Kind: event.Prompt, Project: p.s.project, Harness: "codex",
			Cwd: p.s.cwd, PromptText: old.Payload.Message})
	}
	out := evs[:0]
	for _, e := range evs {
		switch e.Kind {
		case event.Prompt:
			if e.PromptText == p.last.PromptText && e.Time.Sub(p.last.Time).Abs().Seconds() < 5 {
				continue
			}
			p.last = e
		case event.Stop:
		default:
			continue
		}
		out = append(out, e)
	}
	return out
}
