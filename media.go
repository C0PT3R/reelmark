package reelmark

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// Media is everything reelmark reads of one file: its header and a window
// at each end, audio only. It is what the cache keeps. The tail's key
// frames are read apart, only when needed (see Reader.darkFrames).
type Media struct {
	Path        string  `json:"-"`
	Fingerprint string  `json:"fingerprint"`
	Probe       Probe   `json:"probe"`
	Head        *Window `json:"head,omitempty"`
	Tail        *Window `json:"tail,omitempty"`
}

// chunk is how much of a file its fingerprint reads, at its start, middle
// and end.
const chunk = 256 << 10

// FileFingerprint names a file by what is in it: its size and a hash of
// three pieces of it. The same file anywhere has the same; another encode,
// cut or new version, another.
func FileFingerprint(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := st.Size()
	h := sha256.New()
	binary.Write(h, binary.BigEndian, size)
	buf := make([]byte, chunk)
	for _, at := range []int64{0, size/2 - chunk/2, size - chunk} {
		n, err := f.ReadAt(buf, max(at, 0))
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		h.Write(buf[:n])
	}
	return strconv.FormatInt(size, 36) + "-" + hex.EncodeToString(h.Sum(nil))[:32], nil
}

// Windows says how much of each end of a file to read.
type Windows struct {
	HeadMs int64 // from the start; 0: none
	TailMs int64 // up to the end; 0: none
	// MaxShare caps each window to this share of the file's length (0: 0.4),
	// so that a short file's two windows don't cover all of it.
	MaxShare float64
}

// Default windows: ten minutes at the start for intros (cold opens can run
// long), eight at the end of an episode, fifteen at the end of a film,
// whose credits are longer.
var (
	EpisodeWindows = Windows{HeadMs: 10 * 60_000, TailMs: 8 * 60_000}
	FilmWindows    = Windows{HeadMs: 0, TailMs: 15 * 60_000}
)

// key names a cache entry: the file's fingerprint and the windows read.
func (w Windows) key(fingerprint string) string {
	return fmt.Sprintf("%s.h%d.t%d.json", fingerprint, w.HeadMs/1000, w.TailMs/1000)
}

// Reader reads files, through a cache when CacheDir is set.
type Reader struct {
	Tools    Tools
	CacheDir string // "" for no cache
	// Measure, when set, is told of every step done: each read, from the
	// cache or decoded, and each season's matching.
	Measure func(Measure)
}

// cacheVersion changes when what is read changes, so old entries are read
// again.
const cacheVersion = "v1"

// Read returns what reelmark needs of a file, from the cache if it holds it.
func (r Reader) Read(ctx context.Context, path string, w Windows) (*Media, error) {
	fp, err := FileFingerprint(path)
	if err != nil {
		return nil, err
	}
	var cached string
	if r.CacheDir != "" {
		cached = filepath.Join(r.CacheDir, cacheVersion, w.key(fp))
		if b, err := os.ReadFile(cached); err == nil {
			m := &Media{}
			if json.Unmarshal(b, m) == nil && m.Fingerprint == fp {
				m.Path = path
				if w.HeadMs > 0 {
					r.measure(Measure{Step: StepHead, Path: path, Cached: true})
				}
				if w.TailMs > 0 {
					r.measure(Measure{Step: StepTail, Path: path, Cached: true})
				}
				return m, nil
			}
		}
	}
	m, err := r.read(ctx, path, fp, w)
	if err != nil {
		return nil, err
	}
	if cached != "" {
		if err := writeJSON(cached, m); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (r Reader) read(ctx context.Context, path, fp string, w Windows) (*Media, error) {
	began := time.Now()
	p, err := r.Tools.ReadProbe(ctx, path)
	r.measure(Measure{Step: StepProbe, Path: path, Took: time.Since(began), Err: err})
	if err != nil {
		return nil, err
	}
	m := &Media{Path: path, Fingerprint: fp, Probe: p}
	share := w.MaxShare
	if share <= 0 {
		share = 0.4
	}
	capped := func(n int64) int64 { return min(n, int64(float64(p.DurationMs)*share)) }
	if n := capped(w.HeadMs); n > 0 {
		// The head's audio only: its video's dark frames serve nothing
		// (dark credits are looked for in the tail), and decoding key
		// frames was most of a head's cost.
		audio := p
		audio.HasVideo = false
		began := time.Now()
		m.Head, err = r.Tools.ReadWindow(ctx, path, audio, 0, n)
		r.measure(Measure{Step: StepHead, Path: path, LengthMs: n, Took: time.Since(began), Err: err})
		if err != nil {
			return nil, err
		}
	}
	if n := capped(w.TailMs); n > 0 {
		// The tail's audio only too: its key frames are read when no
		// chapter nor shared music found the credits (see darkFrames).
		audio := p
		audio.HasVideo = false
		began := time.Now()
		m.Tail, err = r.Tools.ReadWindow(ctx, path, audio, p.DurationMs-n, n)
		r.measure(Measure{Step: StepTail, Path: path, StartMs: p.DurationMs - n, LengthMs: n, Took: time.Since(began), Err: err})
		if err != nil {
			return nil, err
		}
	}
	return m, nil
}

// darkFrames fills the tail's key frames, with how dark each is, for dark
// credits: read only when no chapter nor shared music found the credits,
// since decoding them was most of a tail's cost. It goes through the cache
// when the reader has one. A tail that has them (cached before they were
// read apart) or a file without video is left as it is.
func (r Reader) darkFrames(ctx context.Context, m *Media) error {
	t := m.Tail
	if t == nil || len(t.Frames) > 0 || !m.Probe.HasVideo {
		return nil
	}
	var cached string
	if r.CacheDir != "" {
		cached = filepath.Join(r.CacheDir, cacheVersion, fmt.Sprintf("%s.dark-%d-%d.json", m.Fingerprint, t.StartMs, t.LengthMs))
		if b, err := os.ReadFile(cached); err == nil {
			var f []Frame
			if json.Unmarshal(b, &f) == nil {
				r.measure(Measure{Step: StepDark, Path: m.Path, StartMs: t.StartMs, LengthMs: t.LengthMs, Cached: true})
				t.Frames = f
				return nil
			}
		}
	}
	video := m.Probe
	video.HasAudio = false
	began := time.Now()
	w, err := r.Tools.ReadWindow(ctx, m.Path, video, t.StartMs, t.LengthMs)
	r.measure(Measure{Step: StepDark, Path: m.Path, StartMs: t.StartMs, LengthMs: t.LengthMs, Took: time.Since(began), Err: err})
	if err != nil {
		return err
	}
	t.Frames = w.Frames
	if cached != "" {
		return writeJSON(cached, w.Frames)
	}
	return nil
}

// darkFrames fills the tail's key frames from the caller's (Analyser.Dark)
// when it has them, else from the reader (Reader.darkFrames).
func (a Analyser) darkFrames(ctx context.Context, m *Media) error {
	t := m.Tail
	if t == nil || len(t.Frames) > 0 || a.Dark == nil {
		return a.Reader.darkFrames(ctx, m)
	}
	all := a.Dark(m.Path)
	if len(all) == 0 {
		return a.Reader.darkFrames(ctx, m)
	}
	t.Frames = []Frame{}
	for _, f := range all {
		if f.AtMs >= t.StartMs && f.AtMs <= t.StartMs+t.LengthMs {
			t.Frames = append(t.Frames, f)
		}
	}
	a.Reader.measure(Measure{Step: StepDark, Path: m.Path, StartMs: t.StartMs, LengthMs: t.LengthMs, Cached: true})
	return nil
}

// writeJSON writes v to path through a temporary file, so a crash never
// leaves half an entry.
func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
