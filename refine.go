package reelmark

import (
	"context"
	"math"
)

// Refining a credits start. Credits found by any signal start a few
// seconds late: a chapter or shared music starts at the first name, after
// the black that follows the story's last shot. The few seconds around the
// start are decoded at refineFPS to find that black, and the start moves to
// its middle.
const (
	refineBackMs  = 90_000 // how far back names on black are followed
	refineAfterMs = 8_000  // how far after the found start a black is near
	// refineAheadMs: how far after a start with no black near the black
	// after the story is looked for (music that begins under the story's
	// last scene).
	refineAheadMs = 30_000
	refineFPS     = 4
	// refineW x refineH: the size frames are decoded at.
	refineW, refineH = 160, 90
	// blackPercent: a frame this dark is black; namesPercent: a frame this
	// dark is names on black (a night scene is darker than darkPercent but
	// not this dark).
	blackPercent = 99
	// blackMeanStep: names lift a black's mean brightness by more than
	// this (see blackEnd).
	blackMeanStep = 0.25
	namesPercent  = 95
	namesDipMs    = 1_000
	// namesStillPercent: names on black, still, are at least this dark
	// (a page of many names is less dark than a single card).
	namesStillPercent = 80
	stillMean         = 0.01
	namesLogoMs       = 20_000
	namesRunMs        = 3_000
	// insetMs, insetPercent: names beside a picture (credits with a clip
	// inset) last up to insetMs between two runs of names, and are this
	// dark, nearly all of them (the story is brighter).
	insetMs      = 40_000
	insetPercent = 50
	insetShare   = 0.9
	// seriesLogoMs: a series' logo between the black after the story and
	// the credits' black lasts at most this long; the black before it is
	// where the credits start, however short.
	seriesLogoMs = 5_000
	// namesNearMs: names that end this close before atMs are where the
	// walk starts (a scrolling roll isn't still).
	namesNearMs = 10_000
	// blackNearMs: the black the credits start in is at most this far
	// before where they were found (or where names on black lead back
	// to). Credits that start on a picture have no black there: a dark
	// moment of the story further back is not theirs.
	blackNearMs = 10_000
)

// ReadFrames decodes the video from startMs for lengthMs at refineFPS,
// small and grey, and measures each frame: how dark it is and its mean
// brightness (see Frame). It reads whole blocks, through the cache.
func (r Reader) ReadFrames(ctx context.Context, path string, startMs, lengthMs int64) ([]Frame, error) {
	return creditsBlocks.read(ctx, r, path, startMs, lengthMs)
}

var creditsBlocks = blockRead[Frame]{
	step: StepCredits, name: "g3", fps: refineFPS, w: refineW, h: refineH,
	at: func(f Frame) int64 { return f.AtMs },
	parse: func(raw []byte, atMs int64) []Frame {
		const w, h = refineW, refineH
		var frames []Frame
		for i := 0; (i+1)*w*h <= len(raw); i++ {
			px := raw[i*w*h : (i+1)*w*h]
			dark, sum := 0, 0
			for _, v := range px {
				sum += int(v)
				if v < 32 {
					dark++
				}
			}
			frames = append(frames, Frame{
				AtMs: atMs + int64(i)*1000/refineFPS,
				Dark: 100 * dark / len(px),
				Mean: float64(sum) / float64(len(px)),
			})
		}
		return frames
	},
}

// creditsStart finds where credits found at atMs really start, from frames
// around it: the black run nearest atMs (within blackNearMs before it),
// then back through the dark frames before it (names on black) to the
// first black run after the story; the start is that run's middle. With
// no black near, it looks ahead (see blackAhead).
func creditsStart(frames []Frame, atMs int64) int64 {
	// The black run nearest atMs.
	near := -1
	for i, f := range frames {
		if f.Dark < blackPercent || f.AtMs < atMs-blackNearMs || f.AtMs > atMs+refineAfterMs {
			continue
		}
		if near < 0 || abs64(f.AtMs-atMs) < abs64(frames[near].AtMs-atMs) {
			near = i
		}
	}
	if near < 0 {
		return blackAhead(frames, atMs)
	}
	// Back through dark frames to the story's last frame.
	first := near
	for first > 0 && frames[first-1].Dark >= namesPercent {
		first--
	}
	// The leading black run of that dark stretch.
	if frames[first].Dark < blackPercent {
		// Names on black right after the story: they start the credits.
		return frames[first].AtMs
	}
	end := blackEnd(frames, first)
	return (frames[first].AtMs + frames[end].AtMs + 1000/refineFPS) / 2
}

// blackAhead finds the black after the story ahead of credits found under
// its last scene (their music begins there): the first black run up to
// refineAheadMs after atMs with names on black right after it (dips up to
// namesDipMs allowed), for at least namesRunMs (a black inside an ending's
// pictures has none). The start is that run's middle; atMs when there is
// none, or when the credits were found on names.
func blackAhead(frames []Frame, atMs int64) int64 {
	// Credits found on names have begun.
	for i := range frames {
		if frames[i].AtMs >= atMs {
			if isNames(frames, i) {
				return atMs
			}
			break
		}
	}
	for i := 0; i < len(frames); i++ {
		if frames[i].AtMs <= atMs || frames[i].Dark < blackPercent {
			continue
		}
		if frames[i].AtMs > atMs+refineAheadMs {
			break
		}
		end := blackEnd(frames, i)
		// Names after it, dips up to namesDipMs allowed (a name fading in).
		first, last := int64(-1), int64(-1)
		for j := end + 1; j < len(frames); j++ {
			if isNames(frames, j) {
				if first < 0 {
					first = frames[j].AtMs
				}
				last = frames[j].AtMs
			} else if frames[j].AtMs-max(last, frames[end].AtMs) > namesDipMs {
				break
			}
		}
		if first >= 0 && last-first >= namesRunMs {
			return (frames[i].AtMs + frames[end].AtMs + 1000/refineFPS) / 2
		}
		i = end
	}
	return atMs
}

// blackEnd returns the last frame of the black run starting at frame i:
// its black frames, until one is both less dark than the first and
// brighter than the darkest so far. Small names on black are as dark as
// black but do both; a black's own level moves its brightness alone.
func blackEnd(frames []Frame, i int) int {
	end, darkest := i, frames[i].Mean
	for end+1 < len(frames) {
		f := frames[end+1]
		if f.Dark < blackPercent || f.Dark < frames[i].Dark && f.Mean-darkest > blackMeanStep {
			break
		}
		end++
		darkest = min(darkest, f.Mean)
	}
	return end
}

func abs64(v int64) int64 { return max(v, -v) }

// refineOutro moves a credits segment's start to where the credits really
// start (see creditsStart). A failure leaves it as it was, and is said.
func (a Analyser) refineOutro(ctx context.Context, path string, s *Segment) error {
	if s == nil || !a.use(FromRefine) {
		return nil
	}
	from := max(s.StartMs-refineBackMs, 0)
	frames, err := a.Reader.ReadFrames(ctx, path, from, s.StartMs-from+refineAheadMs)
	if err != nil || len(frames) == 0 {
		return err
	}
	at := namesBefore(frames, s.StartMs)
	s.StartMs = creditsStart(frames, at)
	return nil
}

// isNames says whether frame i looks like names on black: black, or dark
// and still (a card held, three frames in a row the same). A dark scene of
// the story is as dark, but it moves, if only by its grain.
func isNames(frames []Frame, i int) bool {
	d := frames[i].Dark
	if d >= blackPercent {
		return true
	}
	if d < namesStillPercent {
		return false
	}
	// A card held is the same picture: its mean brightness doesn't move
	// by a hundredth. A still shot of the story has grain: it does.
	still := func(j int) bool {
		return j >= 0 && j < len(frames) && math.Abs(frames[j].Mean-frames[i].Mean) < stillMean
	}
	// Three frames in a row (three quarters of a second) at the same
	// darkness.
	return still(i-1) && (still(i-2) || still(i+1)) || still(i+1) && still(i+2)
}

// namesBefore walks back from atMs through names on black (see isNames;
// dips up to namesDipMs allowed: a name fading in) and returns where they
// begin: credits found by their music often start well into the roll. A
// bright stretch up to namesLogoMs (studio logos between two rolls) is
// crossed when at least namesRunMs of names come before it; a dark moment
// of the story is shorter; names beside a picture, up to insetMs, too.
// A bright stretch up to seriesLogoMs (a series' logo) is crossed back to
// a black before it, where the walk ends.
func namesBefore(frames []Frame, atMs int64) int64 {
	// Runs of names, oldest first.
	type run struct {
		from, to int64
		black    bool // all its frames black
	}
	var runs []run
	var cur *run
	var dipFrom int64 = -1
	for i, f := range frames {
		if f.AtMs > atMs+1000 {
			break
		}
		if isNames(frames, i) {
			if cur != nil && (dipFrom < 0 || f.AtMs-dipFrom <= namesDipMs) {
				cur.to = f.AtMs
				cur.black = cur.black && f.Dark >= blackPercent
			} else {
				runs = append(runs, run{f.AtMs, f.AtMs, f.Dark >= blackPercent})
				cur = &runs[len(runs)-1]
			}
			dipFrom = -1
			continue
		}
		if dipFrom < 0 {
			dipFrom = f.AtMs
		}
	}
	if len(runs) == 0 {
		return atMs
	}
	// inset says whether the frames between from and to are names beside a
	// picture.
	inset := func(from, to int64) bool {
		var n, dark int
		for _, f := range frames {
			if f.AtMs > from && f.AtMs < to {
				n++
				if f.Dark >= insetPercent {
					dark++
				}
			}
		}
		return n > 0 && float64(dark) >= insetShare*float64(n)
	}
	k := len(runs) - 1
	if runs[k].to < atMs-namesNearMs {
		// No names near atMs, but names beside a picture since names
		// before it lead back to them.
		if atMs-runs[k].to > insetMs || runs[k].to-runs[k].from < namesRunMs || !inset(runs[k].to, atMs) {
			return atMs
		}
	}
	for k > 0 {
		gap := runs[k].from - runs[k-1].to
		long := runs[k-1].to-runs[k-1].from >= namesRunMs
		if long && (gap <= namesLogoMs || gap <= insetMs && inset(runs[k-1].to, runs[k].from)) {
			k--
			continue
		}
		if gap <= seriesLogoMs && runs[k-1].black {
			return runs[k-1].from
		}
		break
	}
	return runs[k].from
}
