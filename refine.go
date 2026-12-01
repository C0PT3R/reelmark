package reelmark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// Refining a credits start. Credits found by any signal start a few
// seconds late: a chapter or shared music starts at the first name, after
// the black that follows the story's last shot. The few seconds around the
// start are decoded at refineFPS to find that black, and the start moves to
// its middle.
const (
	refineBackMs  = 90_000 // how far back names on black are followed
	refineAfterMs = 8_000  // how far after the found start
	refineFPS     = 4
	// blackPercent: a frame this dark is black; namesPercent: a frame this
	// dark is names on black (a night scene is darker than darkPercent but
	// not this dark).
	blackPercent = 99
	namesPercent = 95
	namesDipMs   = 1_000
	// namesStillPercent: names on black, still, are at least this dark
	// (a page of many names is less dark than a single card).
	namesStillPercent = 80
	stillMean         = 0.01
	namesLogoMs       = 20_000
	namesRunMs        = 3_000
	// namesNearMs: names that end this close before atMs are where the
	// walk starts (a scrolling roll isn't still).
	namesNearMs = 10_000
)

// ReadFrames decodes the video from startMs for lengthMs at refineFPS,
// small and grey, and measures each frame: how dark it is and its mean
// brightness (see Frame). It goes through the cache when the reader has
// one.
func (r Reader) ReadFrames(ctx context.Context, path string, startMs, lengthMs int64) ([]Frame, error) {
	fp, err := FileFingerprint(path)
	if err != nil {
		return nil, err
	}
	var cached string
	if r.CacheDir != "" {
		cached = filepath.Join(r.CacheDir, cacheVersion, fmt.Sprintf("%s.g3-%d-%d.json", fp, startMs, lengthMs))
		if b, err := os.ReadFile(cached); err == nil {
			var f []Frame
			if json.Unmarshal(b, &f) == nil {
				return f, nil
			}
		}
	}
	t := r.Tools
	threads := t.Threads
	if threads <= 0 {
		threads = 2
	}
	const w, h = 160, 90
	cmd := exec.CommandContext(ctx, t.ffmpeg(), "-nostdin", "-hide_banner", "-loglevel", "error",
		"-threads", strconv.Itoa(threads), "-skip_loop_filter", "all", "-skip_frame", "noref", "-ss", ms(startMs), "-t", ms(lengthMs), "-i", path,
		"-an", "-sn", "-dn", "-map", "0:v:0",
		"-vf", fmt.Sprintf("fps=%d,scale=%d:%d,format=gray", refineFPS, w, h), "-f", "rawvideo", "-")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg %s: %w", path, err)
	}
	raw := out.Bytes()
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
			AtMs: startMs + int64(i)*1000/refineFPS,
			Dark: 100 * dark / len(px),
			Mean: float64(sum) / float64(len(px)),
		})
	}
	if cached != "" {
		if err := writeJSON(cached, frames); err != nil {
			return nil, err
		}
	}
	return frames, nil
}

// creditsStart finds where credits found at atMs really start, from frames
// around it: the black run nearest atMs, then back through the dark frames
// before it (names on black) to the first black run after the story; the
// start is that run's middle. It returns atMs when there is no black near.
func creditsStart(frames []Frame, atMs int64) int64 {
	// The black run nearest atMs.
	near := -1
	for i, f := range frames {
		if f.Dark < blackPercent {
			continue
		}
		if near < 0 || abs64(f.AtMs-atMs) < abs64(frames[near].AtMs-atMs) {
			near = i
		}
	}
	if near < 0 {
		return atMs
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
	end := first
	for end+1 < len(frames) && frames[end+1].Dark >= blackPercent {
		end++
	}
	return (frames[first].AtMs + frames[end].AtMs + 1000/refineFPS) / 2
}

func abs64(v int64) int64 { return max(v, -v) }

// refineOutro moves a credits segment's start to where the credits really
// start (see creditsStart). Errors leave it as it was.
func (a Analyser) refineOutro(ctx context.Context, path string, s *Segment) {
	if s == nil || !a.use(FromRefine) {
		return
	}
	from := max(s.StartMs-refineBackMs, 0)
	frames, err := a.Reader.ReadFrames(ctx, path, from, s.StartMs-from+refineAfterMs)
	if err != nil || len(frames) == 0 {
		return
	}
	at := namesBefore(frames, s.StartMs)
	s.StartMs = creditsStart(frames, at)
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
// begin: credits found by their music often start well into the roll. A bright stretch up to namesLogoMs (studio
// logos between two rolls) is crossed when at least namesRunMs of names
// come before it; a dark moment of the story is shorter.
func namesBefore(frames []Frame, atMs int64) int64 {
	// Runs of names, oldest first.
	type run struct{ from, to int64 }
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
			} else {
				runs = append(runs, run{f.AtMs, f.AtMs})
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
	k := len(runs) - 1
	if runs[k].to < atMs-namesNearMs {
		return atMs // no names near atMs
	}
	for k > 0 && runs[k].from-runs[k-1].to <= namesLogoMs && runs[k-1].to-runs[k-1].from >= namesRunMs {
		k--
	}
	return runs[k].from
}
