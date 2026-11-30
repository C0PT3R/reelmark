package reelmark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	refineBeforeMs = 15_000 // how far back the black may be
	refineAfterMs  = 8_000  // how far after the found start
	refineFPS      = 4
	// blackPercent: a frame this dark is black; namesPercent: a frame this
	// dark is names on black (a night scene is darker than darkPercent but
	// not this dark).
	blackPercent = 99
	namesPercent = 95
)

// ReadFrames decodes the video from startMs for lengthMs at refineFPS,
// small and grey, and measures how dark each frame is. It goes through the
// cache when the reader has one.
func (r Reader) ReadFrames(ctx context.Context, path string, startMs, lengthMs int64) ([]Frame, error) {
	fp, err := FileFingerprint(path)
	if err != nil {
		return nil, err
	}
	var cached string
	if r.CacheDir != "" {
		cached = filepath.Join(r.CacheDir, cacheVersion, fmt.Sprintf("%s.f%d-%d.json", fp, startMs, lengthMs))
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
	cmd := exec.CommandContext(ctx, t.ffmpeg(), "-nostdin", "-hide_banner", "-loglevel", "info",
		"-threads", strconv.Itoa(threads), "-ss", ms(startMs), "-t", ms(lengthMs), "-i", path,
		"-an", "-sn", "-vf", fmt.Sprintf("fps=%d,scale=160:-2,format=gray,blackframe=amount=0:threshold=32", refineFPS),
		"-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg %s: %w", path, err)
	}
	var frames []Frame
	for _, m := range reBlack.FindAllStringSubmatch(stderr.String(), -1) {
		d, _ := strconv.Atoi(m[1])
		frames = append(frames, Frame{AtMs: startMs + seconds(m[2]), Dark: d})
	}
	sortFrames(frames)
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
	from := max(s.StartMs-refineBeforeMs, 0)
	frames, err := a.Reader.ReadFrames(ctx, path, from, refineBeforeMs+refineAfterMs)
	if err != nil || len(frames) == 0 {
		return
	}
	s.StartMs = creditsStart(frames, s.StartMs)
}
