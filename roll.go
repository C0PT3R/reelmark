package reelmark

import (
	"context"
	"image"
)

// Credits rolling up. Some series end on names rolling up a light
// background beside a picture, over music that changes from episode to
// episode: neither shared music nor dark frames find them, and the
// picture beside the names changes too. What they keep is the roll: text
// moving up the screen at a steady pace, to the end. The end of an episode
// still without credits is decoded narrow and tall (a slow roll moves less
// than a line of a small picture between two pictures), and each picture
// is compared with the one before, strip by strip: a strip whose picture
// matches the one before moved up by some lines, much better than
// unmoved, is rolling.
const (
	// rollMs: how much of an episode's end is read for a roll.
	rollMs = 60_000
	// rollW, rollH: the pictures' size, narrow and tall.
	rollW, rollH = 160, 720
	// rollStrips: the picture is compared in this many upright strips (the
	// names often take one side, a still picture the other).
	rollStrips = 4
	// rollMinStep, rollMaxStep: how many lines a strip moves up between two
	// pictures to be rolling (fewer is a camera's shake; the fastest roll
	// moves about rollMaxStep/2).
	rollMinStep, rollMaxStep = 3, 64
	// rollGain: a strip moved when, moved up, it differs from the picture
	// before by at most this share of what it differs unmoved.
	rollGain = 0.9
	// rollGapMs: a roll goes on over this long without a rolling picture
	// (pictures sampled unevenly, a slow roll moving every other picture,
	// a still card).
	rollGapMs = 1_500
	// minRollMs: a roll lasts at least this long (a camera tilting up over
	// a scene is shorter).
	minRollMs = 8_000
	// rollNearMs: it ends at most this far from the file's end (a logo
	// after it).
	rollNearMs = 6_000
)

// Roll says whether an episode's picture at AtMs moved up from the one
// before (see the settings above).
type Roll struct {
	AtMs int64 `json:"t"`
	Up   bool  `json:"u,omitempty"`
}

var rollBlocks = blockRead[Roll]{
	step: StepRoll, name: "roll4", fps: recapFPS, w: rollW, h: rollH,
	at: func(r Roll) int64 { return r.AtMs },
	parse: func(raw []byte, atMs int64) []Roll {
		size := rollW * rollH
		rolls := make([]Roll, 0, len(raw)/size)
		var prev *image.Gray
		for i := 0; (i+1)*size <= len(raw); i++ {
			img := &image.Gray{Pix: raw[i*size : (i+1)*size], Stride: rollW, Rect: image.Rect(0, 0, rollW, rollH)}
			rolls = append(rolls, Roll{AtMs: atMs + int64(i)*1000/recapFPS, Up: prev != nil && rolledUp(prev, img)})
			prev = img
		}
		return rolls
	},
}

// ReadRoll reads the last rollMs of a file for a roll, through the cache.
func (r Reader) ReadRoll(ctx context.Context, path string, durationMs int64) ([]Roll, error) {
	from := max(durationMs-rollMs, 0)
	return rollBlocks.read(ctx, r, path, from, durationMs-from)
}

// rolledUp says whether some strip of cur is prev's moved up.
func rolledUp(prev, cur *image.Gray) bool {
	w, h := cur.Rect.Dx(), cur.Rect.Dy()
	sw := w / rollStrips
	for s := 0; s < rollStrips; s++ {
		x0 := s * sw
		// diff is how much cur differs from prev moved up by dy lines, per
		// pixel (every other line is enough).
		diff := func(dy int) float64 {
			var sum, n int
			for y := 0; y+dy < h; y += 2 {
				a := cur.Pix[y*cur.Stride+x0 : y*cur.Stride+x0+sw]
				b := prev.Pix[(y+dy)*prev.Stride+x0 : (y+dy)*prev.Stride+x0+sw]
				for x := range a {
					d := int(a[x]) - int(b[x])
					if d < 0 {
						d = -d
					}
					sum += d
				}
				n += sw
			}
			return float64(sum) / float64(n)
		}
		still := diff(0)
		if still == 0 {
			continue
		}
		best, step := still, 0
		for dy := 1; dy <= rollMaxStep; dy++ {
			if v := diff(dy); v < best {
				best, step = v, dy
			}
		}
		if step >= rollMinStep && best <= rollGain*still {
			return true
		}
	}
	return false
}

// rollCredits finds credits as the last roll in an episode's end: rolling
// pictures with at most rollGapMs between two, lasting at least minRollMs
// and ending within rollNearMs of the file's end. The credits start with
// the picture before the first rolling one, and run to the end.
func rollCredits(rolls []Roll, durationMs int64) *Segment {
	// The last run long enough (a picture moving up alone after it, a
	// shake, doesn't end it).
	first, last := -1, -1
	for i := len(rolls) - 1; i >= 0; i-- {
		if !rolls[i].Up {
			continue
		}
		if last >= 0 && rolls[first].AtMs-rolls[i].AtMs > rollGapMs {
			if rolls[last].AtMs-rolls[first].AtMs >= minRollMs {
				break
			}
			last = -1
		}
		if last < 0 {
			last = i
		}
		first = i
	}
	if last < 0 || rolls[last].AtMs-rolls[first].AtMs < minRollMs || durationMs-rolls[last].AtMs > rollNearMs {
		return nil
	}
	at := rolls[first].AtMs
	if first > 0 {
		at = rolls[first-1].AtMs
	}
	return &Segment{Kind: Outro, StartMs: at, EndMs: durationMs, Signal: FromRoll}
}

// roll reads an episode's end for credits rolling (see rollCredits).
func (a Analyser) roll(ctx context.Context, m *Media) (*Segment, error) {
	if !m.Probe.HasVideo {
		return nil, nil
	}
	rolls, err := a.Reader.ReadRoll(ctx, m.Path, m.Probe.DurationMs)
	if err != nil {
		return nil, err
	}
	return rollCredits(rolls, m.Probe.DurationMs), nil
}
