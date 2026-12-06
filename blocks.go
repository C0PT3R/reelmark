package reelmark

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// blockMs: pictures and frames are decoded and cached in blocks this long,
// aligned on the file's start, so that reads of other stretches of a file
// (a credits look whose start moved when its season ran again, an earlier
// episode's start read up to another episode's titles) share them.
const blockMs = 30_000

// blockRead says how one kind of picture is read in blocks.
type blockRead[T any] struct {
	step Step
	// name names its blocks in the cache: <fingerprint>.<name>.b<block>.json.
	name  string
	fps   int
	w, h  int
	parse func(raw []byte, atMs int64) []T // the pictures decoded from atMs
	at    func(T) int64
}

// read returns the pictures from startMs for lengthMs: from the cache's
// blocks, and the blocks it lacks decoded in one go, from the first to the
// last missing one, and cached. It is measured once, as decoded (the
// stretch decoded) or cached (the stretch asked, nothing decoded).
func (b blockRead[T]) read(ctx context.Context, r Reader, path string, startMs, lengthMs int64) ([]T, error) {
	if lengthMs <= 0 {
		return nil, nil
	}
	fp, err := FileFingerprint(path)
	if err != nil {
		return nil, err
	}
	first, last := startMs/blockMs, (startMs+lengthMs-1)/blockMs
	blocks := make([][]T, last-first+1)
	file := func(i int64) string {
		return filepath.Join(r.CacheDir, cacheVersion, fmt.Sprintf("%s.%s.b%d.json", fp, b.name, i))
	}
	from, to := int64(-1), int64(-1) // the missing blocks' span
	for i := first; i <= last; i++ {
		if r.CacheDir != "" {
			if raw, err := os.ReadFile(file(i)); err == nil {
				var p []T
				if json.Unmarshal(raw, &p) == nil {
					blocks[i-first] = p
					continue
				}
			}
		}
		if from < 0 {
			from = i
		}
		to = i
	}
	if from < 0 {
		r.measure(Measure{Step: b.step, Path: path, StartMs: startMs, LengthMs: lengthMs, Cached: true})
	} else {
		s, n := from*blockMs, (to-from+1)*blockMs
		began := time.Now()
		raw, gpu, err := r.Tools.pictures(ctx, path, s, n, b.fps, b.w, b.h)
		r.measure(Measure{Step: b.step, Path: path, StartMs: s, LengthMs: n, GPU: gpu, Took: time.Since(began), Err: err})
		if err != nil {
			return nil, err
		}
		decoded := make([][]T, to-from+1)
		for _, p := range b.parse(raw, s) {
			if i := (b.at(p) - s) / blockMs; i < int64(len(decoded)) {
				decoded[i] = append(decoded[i], p)
			}
		}
		for i, p := range decoded {
			if p == nil {
				p = []T{} // past the file's end: cached as none
			}
			blocks[from-first+int64(i)] = p
			if r.CacheDir != "" {
				if err := writeJSON(file(from+int64(i)), p); err != nil {
					return nil, err
				}
			}
		}
	}
	var out []T
	for _, p := range blocks {
		for _, q := range p {
			if at := b.at(q); at >= startMs && at < startMs+lengthMs {
				out = append(out, q)
			}
		}
	}
	return out, nil
}
