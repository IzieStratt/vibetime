package fakeinput

import "time"

// Periodic finds input that arrives on a fixed beat with nothing in between: what a jiggler
// gadget or a "move the mouse every 30 seconds" script produces. A person's input is never that
// even. It needs only the time since the last input, sampled every few seconds; the time of
// each input is worked out to the millisecond from that, so the sampling rate doesn't matter
// as long as it is shorter than the beat.
type Periodic struct {
	// MinGap: inputs closer together than this are someone using the computer, which breaks
	// the beat. Default 5s.
	MinGap time.Duration
	// Beats: how many equal gaps in a row count as a beat. Default 6.
	Beats int

	last  time.Time
	gaps  []time.Duration
	on    bool
	since time.Time
}

// tolerance is how far a gap may stray from the others: 1s, or 3% for long beats.
func tolerance(g time.Duration) time.Duration {
	if t := g * 3 / 100; t > time.Second {
		return t
	}
	return time.Second
}

// Observe takes one sample and reports whether input is on a beat now, and since when.
func (p *Periodic) Observe(now time.Time, idle time.Duration) (bool, time.Time) {
	minGap, beats := p.MinGap, p.Beats
	if minGap == 0 {
		minGap = 5 * time.Second
	}
	if beats == 0 {
		beats = 6
	}
	input := now.Add(-idle)
	if p.last.IsZero() {
		p.last = input
		return false, time.Time{}
	}
	d := input.Sub(p.last)
	if d < 500*time.Millisecond { // the same input seen again (or a clock step back)
		if d < -500*time.Millisecond {
			p.last, p.gaps, p.on = input, nil, false
		}
		return p.on, p.since
	}
	p.last = input
	if d < minGap {
		p.gaps, p.on = nil, false
		return false, time.Time{}
	}
	p.gaps = append(p.gaps, d)
	// Keep the longest run of gaps, ending now, that all match the newest one.
	tol := tolerance(d)
	i := len(p.gaps) - 1
	for i > 0 {
		if g := p.gaps[i-1] - d; g > tol || g < -tol {
			break
		}
		i--
	}
	p.gaps = p.gaps[i:]
	if len(p.gaps) > 64 {
		p.gaps = p.gaps[len(p.gaps)-64:]
	}
	if len(p.gaps) >= beats {
		if !p.on {
			var sum time.Duration
			for _, g := range p.gaps {
				sum += g
			}
			p.since = input.Add(-sum)
		}
		p.on = true
	} else {
		p.on = false
	}
	return p.on, p.since
}
