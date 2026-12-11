package reelmark

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// Tools says which programs to run. The zero value runs "ffmpeg" and
// "ffprobe" from the PATH.
type Tools struct {
	FFmpeg  string
	FFprobe string
	// Threads caps the decoder threads of each ffmpeg run (0: 2).
	Threads int
	// GPU, when "cuda", decodes the small pictures reelmark reads (an
	// episode's start, the credits' start) on an NVIDIA GPU: four to eight
	// times faster than the processor, and the processor is left free. If
	// the GPU fails, the processor decodes.
	GPU string
	// Demuxer, when set, is the ffmpeg demuxer (-f) to read a file as:
	// the caller's own sniff of it, so a file that is really a playlist
	// or a concat list is never read as one; "" refuses the file. Unset,
	// ffmpeg guesses (the command line). Files are read with the file
	// protocol only, always.
	Demuxer func(path string) string
	// Nice, from 1 to 19, lowers each ffmpeg and ffprobe run's priority
	// to that (0: as the caller's).
	Nice int
}

// errNoDemuxer is a file Tools.Demuxer gives no demuxer for.
var errNoDemuxer = errors.New("reelmark: not a type read")

// input is ffmpeg's or ffprobe's input arguments for path: the file
// protocol only, the demuxer the caller gives.
func (t Tools) input(path string, ffprobe bool) ([]string, error) {
	a := []string{"-protocol_whitelist", "file"}
	if t.Demuxer != nil {
		d := t.Demuxer(path)
		if d == "" {
			return nil, fmt.Errorf("%s: %w", path, errNoDemuxer)
		}
		a = append(a, "-f", d)
	}
	if !ffprobe {
		a = append(a, "-i")
	}
	return append(a, "file:"+path), nil
}

// run runs cmd to its end, its priority lowered (Nice).
func (t Tools) run(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	if t.Nice > 0 {
		lower(cmd.Process.Pid, min(t.Nice, 19))
	}
	return cmd.Wait()
}

// pictures reads the video of path from startMs (when above 0) for
// lengthMs as raw grey pictures of w x h, fps a second: on the GPU when
// set, else (or if it fails) on the processor. gpu says which decoded them.
func (t Tools) pictures(ctx context.Context, path string, startMs, lengthMs int64, fps, w, h int) (b []byte, gpu bool, err error) {
	in, err := t.input(path, false)
	if err != nil {
		return nil, false, err
	}
	run := func(pre []string, vf string) ([]byte, error) {
		args := []string{"-nostdin", "-hide_banner", "-loglevel", "error"}
		args = append(args, pre...)
		if startMs > 0 {
			args = append(args, "-ss", ms(startMs))
		}
		args = append(args, "-t", ms(lengthMs))
		args = append(args, in...)
		args = append(args, "-an", "-sn", "-dn", "-map", "0:v:0", "-vf", vf, "-f", "rawvideo", "-")
		cmd := exec.CommandContext(ctx, t.ffmpeg(), args...)
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := t.run(cmd); err != nil {
			return nil, fmt.Errorf("ffmpeg %s: %w", path, err)
		}
		return out.Bytes(), nil
	}
	if t.GPU == "cuda" {
		b, err := run([]string{"-hwaccel", "cuda", "-hwaccel_output_format", "cuda"},
			fmt.Sprintf("fps=%d,scale_cuda=%d:%d:format=nv12,hwdownload,format=nv12,format=gray", fps, w, h))
		if err == nil && len(b) > 0 || ctx.Err() != nil {
			return b, true, err
		}
	}
	threads := t.Threads
	if threads <= 0 {
		threads = 2
	}
	// Small pictures sampled a few times a second need neither the
	// deblocking filter nor the frames no other frame refers to: skipping
	// both more than halves the decoding.
	b, err = run([]string{"-threads", strconv.Itoa(threads), "-skip_loop_filter", "all", "-skip_frame", "noref"},
		fmt.Sprintf("fps=%d,scale=%d:%d,format=gray", fps, w, h))
	return b, false, err
}

func (t Tools) ffmpeg() string  { return or(t.FFmpeg, "ffmpeg") }
func (t Tools) ffprobe() string { return or(t.FFprobe, "ffprobe") }

func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// KeyFrameFilter is the ffmpeg filter chain that measures how dark each
// key frame is (decoded with -skip_frame nokey): a caller that decodes a
// file's key frames anyway (for seek-bar previews) can measure them with
// it, and give them to Analyser.Dark. blackframe sets each frame's
// lavfi.blackframe.pblack, the share of its pixels darker than 32.
const KeyFrameFilter = "scale=160:-2,format=gray,blackframe=amount=0:threshold=32"

// Probe is what a file's header says: its length and chapters.
type Probe struct {
	DurationMs int64     `json:"durationMs"`
	Chapters   []Chapter `json:"chapters,omitempty"`
	HasAudio   bool      `json:"hasAudio"`
	HasVideo   bool      `json:"hasVideo"`
}

// ReadProbe runs ffprobe on a file.
func (t Tools) ReadProbe(ctx context.Context, path string) (Probe, error) {
	in, err := t.input(path, true)
	if err != nil {
		return Probe{}, err
	}
	cmd := exec.CommandContext(ctx, t.ffprobe(), append([]string{"-v", "error", "-of", "json",
		"-show_entries", "format=duration:stream=codec_type:chapter=start_time,end_time:chapter_tags=title"}, in...)...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := t.run(cmd); err != nil {
		return Probe{}, fmt.Errorf("ffprobe %s: %w", path, err)
	}
	out := stdout.Bytes()
	// Only the fields read here are declared; the rest of ffprobe's JSON
	// is skipped. ffprobe writes numbers as strings.
	var raw struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			CodecType string `json:"codec_type"`
		} `json:"streams"`
		Chapters []struct {
			Start string            `json:"start_time"`
			End   string            `json:"end_time"`
			Tags  map[string]string `json:"tags"`
		} `json:"chapters"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return Probe{}, fmt.Errorf("ffprobe %s: %w", path, err)
	}
	p := Probe{DurationMs: seconds(raw.Format.Duration)}
	for _, s := range raw.Streams {
		p.HasAudio = p.HasAudio || s.CodecType == "audio"
		p.HasVideo = p.HasVideo || s.CodecType == "video"
	}
	for _, c := range raw.Chapters {
		p.Chapters = append(p.Chapters, Chapter{StartMs: seconds(c.Start), EndMs: seconds(c.End), Title: c.Tags["title"]})
	}
	return p, nil
}

// seconds turns ffmpeg's "12.345" into 12345 milliseconds (0 if unreadable).
func seconds(s string) int64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(f) {
		return 0
	}
	return int64(math.Round(f * 1000))
}

// Window is what one ffmpeg run read of a stretch of a file.
type Window struct {
	StartMs  int64 `json:"startMs"`
	LengthMs int64 `json:"lengthMs"`
	// Prints are the Chromaprint fingerprint's frames of the audio, one
	// every FrameMs from StartMs.
	Prints []uint32 `json:"prints,omitempty"`
	// Frames are the video's key frames, with how dark each is.
	Frames []Frame `json:"frames,omitempty"`
	// Silences are the stretches of silence in the audio.
	Silences []Span `json:"silences,omitempty"`
}

// Frame is one decoded video frame: when it is shown and the share of its
// pixels that are dark, in percent.
type Frame struct {
	AtMs int64 `json:"t"`
	Dark int   `json:"d"`
	// Mean is the frame's mean brightness, 0 to 255 (set by ReadFrames
	// only).
	Mean float64 `json:"m,omitempty"`
}

// FrameMs is how long one Chromaprint frame lasts: Chromaprint hashes
// 4096-sample frames of 11,025 Hz audio, a third of a frame apart.
const FrameMs = 4096.0 / 3 / 11025 * 1000

// Time is the file time, in milliseconds, of the window's i-th print.
func (w *Window) Time(i int) int64 {
	return w.StartMs + int64(math.Round(float64(i)*FrameMs))
}

var (
	reBlack   = regexp.MustCompile(`pblack:(\d+) .*?t:([0-9.]+)`)
	reSilence = regexp.MustCompile(`silence_(start|end): (-?[0-9.]+)`)
)

// ReadWindow decodes the stretch of a file that starts at startMs and lasts
// lengthMs, in one ffmpeg run: the audio is fingerprinted and searched for
// silences, and the video's key frames only are decoded, small and grey,
// to measure their darkness. Key frames only keep it cheap (a 4K file is
// read at the cost of a few hundred small pictures), at the price of a few
// seconds' precision.
func (t Tools) ReadWindow(ctx context.Context, path string, p Probe, startMs, lengthMs int64) (*Window, error) {
	threads := t.Threads
	if threads <= 0 {
		threads = 2
	}
	in, err := t.input(path, false)
	if err != nil {
		return nil, err
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "info",
		"-threads", strconv.Itoa(threads), "-skip_frame", "nokey",
		"-ss", ms(startMs), "-t", ms(lengthMs)}
	args = append(args, in...)
	var graph []string
	if p.HasAudio {
		// 11,025 Hz mono is what Chromaprint works on anyway; converting
		// first keeps the split cheap.
		graph = append(graph,
			"[0:a:0]aresample=11025,aformat=sample_fmts=s16:channel_layouts=mono,asplit[fp][s]",
			"[s]silencedetect=n=-50dB:d=0.4[so]")
	}
	if p.HasVideo {
		graph = append(graph, "[0:v:0]"+KeyFrameFilter+"[vo]")
	}
	if len(graph) == 0 {
		return &Window{StartMs: startMs, LengthMs: lengthMs}, nil
	}
	// The fingerprint goes to stdout; the measuring filters' outputs go to
	// a null output (sinks inside the graph trip an ffmpeg assertion when
	// the cut ends at the end of the file).
	args = append(args, "-filter_complex", strings.Join(graph, ";"))
	if p.HasAudio {
		args = append(args, "-map", "[fp]", "-f", "chromaprint", "-fp_format", "raw", "pipe:1", "-map", "[so]")
	}
	if p.HasVideo {
		args = append(args, "-map", "[vo]")
	}
	args = append(args, "-f", "null", "-")
	cmd := exec.CommandContext(ctx, t.ffmpeg(), args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := t.run(cmd); err != nil {
		tail := stderr.String()
		if len(tail) > 500 {
			tail = tail[len(tail)-500:]
		}
		return nil, fmt.Errorf("ffmpeg %s: %w: %s", path, err, tail)
	}
	w := &Window{StartMs: startMs, LengthMs: lengthMs}
	// The raw fingerprint is a list of little-endian 32-bit numbers.
	raw := stdout.Bytes()
	for i := 0; i+4 <= len(raw); i += 4 {
		w.Prints = append(w.Prints, binary.LittleEndian.Uint32(raw[i:]))
	}
	// The filters write their findings to the log. Their times count from
	// the window's start (ffmpeg starts the cut at zero).
	var open int64 = -1
	sc := bufio.NewScanner(&stderr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if m := reBlack.FindStringSubmatch(line); m != nil {
			d, _ := strconv.Atoi(m[1])
			w.Frames = append(w.Frames, Frame{AtMs: startMs + seconds(m[2]), Dark: d})
		} else if m := reSilence.FindStringSubmatch(line); m != nil {
			at := max(startMs+seconds(m[2]), startMs)
			if m[1] == "start" {
				open = at
			} else if open >= 0 {
				w.Silences = append(w.Silences, Span{open, at})
				open = -1
			}
		}
	}
	if open >= 0 { // silent until the window's end
		w.Silences = append(w.Silences, Span{open, startMs + lengthMs})
	}
	// Key frames can come out of order (the first one is sometimes logged
	// late); keep them sorted by time.
	sortFrames(w.Frames)
	return w, nil
}

// ms writes milliseconds as seconds for ffmpeg's options.
func ms(v int64) string { return strconv.FormatFloat(float64(v)/1000, 'f', 3, 64) }

func sortFrames(f []Frame) {
	// Insertion sort: the list is nearly sorted already.
	for i := 1; i < len(f); i++ {
		for j := i; j > 0 && f[j].AtMs < f[j-1].AtMs; j-- {
			f[j], f[j-1] = f[j-1], f[j]
		}
	}
}
