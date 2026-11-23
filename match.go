package reelmark

import "math/bits"

// Matching settles when two fingerprint frames count as the same sound.
type Matching struct {
	// MaxBits is how many of a frame's 32 bits may differ (0: 6).
	MaxBits int
	// MaxGap is how many frames in a row may differ inside a shared run
	// (0: 24, about three seconds), so a sound effect over the theme
	// doesn't cut it in two.
	MaxGap int
}

func (m Matching) maxBits() int {
	if m.MaxBits <= 0 {
		return 6
	}
	return m.MaxBits
}

func (m Matching) maxGap() int {
	if m.MaxGap <= 0 {
		return 24
	}
	return m.MaxGap
}

// Run is a stretch shared by two fingerprints: frames [A0, A1) of the
// first sound like frames [B0, B1) of the second.
type Run struct {
	A0, A1, B0, B1 int
	Matched        int // frames that matched within the run
}

// Len is the run's length in frames.
func (r Run) Len() int { return r.A1 - r.A0 }

// SharedRuns finds the longest stretch that two fingerprints share, for
// every shift of one against the other, and returns the runs at least
// minFrames long, longest first, at most one per stretch of a.
//
// Each shift lines frame i of a up with frame i-shift of b. Along it, a
// frame matches when the two differ by at most MaxBits bits; a run starts at
// a match and goes on while no more than MaxGap frames in a row differ.
// Every shift is tried (a few million cheap comparisons for ten minutes of
// audio), so a theme that moves from one episode to the next, after a
// longer or shorter cold open, is found wherever it is.
func (m Matching) SharedRuns(a, b []uint32, minFrames int) []Run {
	maxBits, maxGap := m.maxBits(), m.maxGap()
	var runs []Run
	for shift := -(len(b) - 1); shift < len(a); shift++ {
		i0 := max(0, shift)
		i1 := min(len(a), len(b)+shift)
		var best, cur Run
		inRun := false
		last := 0
		for i := i0; i < i1; i++ {
			if bits.OnesCount32(a[i]^b[i-shift]) > maxBits {
				if inRun && i-last > maxGap {
					inRun = false
				}
				continue
			}
			if !inRun {
				cur = Run{A0: i, B0: i - shift}
				inRun = true
			}
			last = i
			cur.A1, cur.B1 = i+1, i-shift+1
			cur.Matched++
			if cur.Len() > best.Len() {
				best = cur
			}
		}
		if best.Len() >= minFrames && best.Matched*2 >= best.Len() && (varied(a[best.A0:best.A1]) || varied(b[best.B0:best.B1])) {
			runs = append(runs, best)
		}
	}
	return keepLongest(runs)
}

// varied tells real sound from silence or a held tone: those give the same
// frame again and again, and would match anything else that is quiet.
func varied(p []uint32) bool {
	if len(p) < 2 {
		return false
	}
	same := 0
	for i := 1; i < len(p); i++ {
		if bits.OnesCount32(p[i]^p[i-1]) <= 2 {
			same++
		}
	}
	return same*2 < len(p)
}

// keepLongest sorts runs longest first and drops any that overlaps a longer
// one on a's side: neighbouring shifts find the same stretch again.
func keepLongest(runs []Run) []Run {
	// Insertion sort, longest first: the lists are short.
	for i := 1; i < len(runs); i++ {
		for j := i; j > 0 && runs[j].Len() > runs[j-1].Len(); j-- {
			runs[j], runs[j-1] = runs[j-1], runs[j]
		}
	}
	var kept []Run
	for _, r := range runs {
		overlaps := false
		for _, k := range kept {
			if r.A0 < k.A1 && k.A0 < r.A1 {
				overlaps = true
				break
			}
		}
		if !overlaps {
			kept = append(kept, r)
		}
	}
	return kept
}
