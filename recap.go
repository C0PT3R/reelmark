package reelmark

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// Recaps by picture. A recap is made of clips of earlier episodes: its
// pictures were seen before. The caller hands reelmark the pictures it
// already has of each episode (a media server's seek-bar previews: one
// small picture every few seconds); reelmark compares the start of an
// episode, decoded at recapFPS, with the pictures of the episodes before
// it in the season.

// Picture is one picture of an episode: when it is shown and its hash
// (see HashPicture).
type Picture struct {
	AtMs int64  `json:"t"`
	Hash uint64 `json:"h"`
	// Black says the picture is black (set for an episode's own start,
	// where a recap's end is looked for).
	Black bool `json:"b,omitempty"`
}

// HashPicture is a picture's difference hash: the picture shrunk to 9 x 8
// grey, one bit per pair of neighbours (is the right one brighter?). Two
// pictures of the same frame, scaled or compressed differently, differ by a
// few bits; two different frames by about half.
//
// An episode's own start is hashed the same way, from pictures of the same
// size (see ReadStart): the way a picture is shrunk moves a hash by a few
// bits, so both sides must shrink alike.
func HashPicture(img image.Image) uint64 {
	c := cellsOf(img)
	return hashCells(func(r, k int) uint64 { return c[r][k] })
}

// cellsOf shrinks a picture to 9 x 8 grey (0 to 255): each cell the mean
// brightness of the pixels in it.
func cellsOf(img image.Image) [8][9]uint64 {
	b := img.Bounds()
	var cells, counts [8][9]uint64
	g, isGray := img.(*image.Gray)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		cy := (y - b.Min.Y) * 8 / b.Dy()
		for x := b.Min.X; x < b.Max.X; x++ {
			cx := (x - b.Min.X) * 9 / b.Dx()
			var v uint64
			if isGray {
				v = uint64(g.GrayAt(x, y).Y)
			} else {
				r, gr, bl, _ := img.At(x, y).RGBA()
				v = (299*uint64(r) + 587*uint64(gr) + 114*uint64(bl)) / 1000 >> 8
			}
			cells[cy][cx] += v
			counts[cy][cx]++
		}
	}
	for r := range cells {
		for c := range cells[r] {
			if counts[r][c] > 0 {
				cells[r][c] /= counts[r][c]
			}
		}
	}
	return cells
}

// hashGrey hashes a 9 x 8 grey picture, row by row.
func hashGrey(p []byte) uint64 {
	return hashCells(func(r, c int) uint64 { return uint64(p[r*9+c]) })
}

func hashCells(at func(r, c int) uint64) uint64 {
	var h uint64
	for r := 0; r < 8; r++ {
		for c := 0; c < 8; c++ {
			h <<= 1
			if at(r, c) < at(r, c+1) {
				h |= 1
			}
		}
	}
	return h
}

// Recap settings.
const (
	recapFPS    = 4       // the start of an episode is decoded at this rate
	recapReadMs = 180_000 // that much of it
	// startW x startH: the size the start is decoded at, about a seek-bar
	// thumbnail's.
	startW, startH = 320, 180
	// startStepMs: start reads are rounded up to this.
	startStepMs = 30_000
	// recapBits: two pictures are the same frame when their hashes differ
	// by at most this many bits.
	recapBits = 5
	// recapMaxStartMs: a recap's first picture seen before is within this
	// of the start (after studio logos).
	recapMaxStartMs = 45_000
	// recapMaxGapMs: the longest stretch with no picture seen before
	// inside a recap. Seek-bar pictures are sparse (one every ten seconds)
	// and a recap's clips short, so most clips find none.
	recapMaxGapMs = 20_000
	// recapToBlackMs: after its last picture seen before, a recap runs on
	// to a black within this, and ends in its middle (clips seen before are
	// sparse; the recap's last ones often find none).
	recapToBlackMs = 60_000
	// recapSameSpotMs: a picture seen this close to the same time in an
	// earlier episode is a repeated opening.
	recapSameSpotMs = 20_000
	// recapGenericMs: an earlier picture matching moments of the start
	// further apart than this is generic.
	recapGenericMs = 6_000
	// blackLevel: a 9 x 8 grey picture with no cell brighter than this is
	// black.
	blackLevel = 20
)

// plainHash says whether a hash is of a nearly flat picture (black, a
// fade): those match each other and say nothing.
func plainHash(h uint64) bool {
	n := bits.OnesCount64(h)
	return n < 8 || n > 56
}

// ReadStart hashes the first lengthMs of a file's video at recapFPS (at
// most recapReadMs; rounded up to startStepMs, so that episodes with
// titles at about the same time share their reads), through the cache.
func (r Reader) ReadStart(ctx context.Context, path string, lengthMs int64) ([]Picture, error) {
	lengthMs = min(max((lengthMs+startStepMs-1)/startStepMs*startStepMs, startStepMs), recapReadMs)
	fp, err := FileFingerprint(path)
	if err != nil {
		return nil, err
	}
	var cached string
	if r.CacheDir != "" {
		cached = filepath.Join(r.CacheDir, cacheVersion, fmt.Sprintf("%s.start4-%d.json", fp, lengthMs))
		if b, err := os.ReadFile(cached); err == nil {
			var p []Picture
			if json.Unmarshal(b, &p) == nil {
				return p, nil
			}
		}
	}
	t := r.Tools
	threads := t.Threads
	if threads <= 0 {
		threads = 2
	}
	// Pictures the size of seek-bar thumbnails, hashed like them (see
	// HashPicture). Small pictures sampled 4 times a second need neither
	// the deblocking filter nor the frames no other frame refers to:
	// skipping both more than halves the decoding.
	cmd := exec.CommandContext(ctx, t.ffmpeg(), "-nostdin", "-hide_banner", "-loglevel", "error",
		"-threads", strconv.Itoa(threads), "-skip_loop_filter", "all", "-skip_frame", "noref", "-t", ms(lengthMs), "-i", path,
		"-an", "-sn", "-dn", "-map", "0:v:0",
		"-vf", fmt.Sprintf("fps=%d,scale=%d:%d,format=gray", recapFPS, startW, startH),
		"-f", "rawvideo", "-")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg %s: %w", path, err)
	}
	raw := out.Bytes()
	size := startW * startH
	pics := make([]Picture, 0, len(raw)/size)
	for i := 0; (i+1)*size <= len(raw); i++ {
		img := &image.Gray{Pix: raw[i*size : (i+1)*size], Stride: startW, Rect: image.Rect(0, 0, startW, startH)}
		cells := cellsOf(img)
		black := true
		for _, row := range cells {
			for _, v := range row {
				if v > blackLevel {
					black = false
				}
			}
		}
		pics = append(pics, Picture{
			AtMs:  int64(i) * 1000 / recapFPS,
			Hash:  hashCells(func(r, c int) uint64 { return cells[r][c] }),
			Black: black,
		})
	}
	if cached != "" {
		if err := writeJSON(cached, pics); err != nil {
			return nil, err
		}
	}
	return pics, nil
}

// seenBefore says, for each picture of an episode's start, whether it is
// one of the earlier episodes' pictures. An earlier picture that matches
// moments of the start more than recapGenericMs apart is generic (a dark,
// plain frame looks like many others) and counts for none; so does one at
// about the same time in both (an opening every episode repeats: a
// prologue, a narration, a logo).
func seenBefore(start []Picture, earlier [][]Picture) []bool {
	seen := make([]bool, len(start))
	for _, e := range earlier {
		for _, q := range e {
			if plainHash(q.Hash) {
				continue
			}
			var hits []int
			for i, p := range start {
				if !plainHash(p.Hash) && bits.OnesCount64(p.Hash^q.Hash) <= recapBits {
					hits = append(hits, i)
				}
			}
			if len(hits) == 0 || start[hits[len(hits)-1]].AtMs-start[hits[0]].AtMs > recapGenericMs {
				continue
			}
			if abs64(start[hits[0]].AtMs-q.AtMs) < recapSameSpotMs {
				continue
			}
			for _, i := range hits {
				seen[i] = true
			}
		}
	}
	return seen
}

// repeatedOpening says, for each picture of an episode's start, whether an
// earlier episode's start has it at about the same time: an opening every
// episode repeats.
func repeatedOpening(start []Picture, starts [][]Picture) []bool {
	rep := make([]bool, len(start))
	for i, p := range start {
		if plainHash(p.Hash) {
			continue
		}
	search:
		for _, e := range starts {
			for _, q := range e {
				if q.AtMs < p.AtMs-recapSameSpotMs {
					continue
				}
				if q.AtMs > p.AtMs+recapSameSpotMs {
					break
				}
				if bits.OnesCount64(p.Hash^q.Hash) <= recapBits && !plainHash(q.Hash) {
					rep[i] = true
					break search
				}
			}
		}
	}
	return rep
}

// recapFromPictures finds a recap at the start of an episode from which of
// its pictures were seen before: from the first (within recapMaxStartMs),
// on while no more than recapMaxGapMs passes without one, to the last.
// stopMs, when above zero, is where it must end at the latest (the intro's
// start). A recap needs at least two pictures seen before, minRecapMs
// apart at least.
func recapFromPictures(start []Picture, seen []bool, stopMs int64) *Segment {
	first, last, n := -1, -1, 0
	for i, s := range seen {
		at := start[i].AtMs
		if stopMs > 0 && at >= stopMs {
			break
		}
		if !s {
			continue
		}
		if first < 0 {
			if at > recapMaxStartMs {
				break
			}
			first = i
		} else if at-start[last].AtMs > recapMaxGapMs {
			break
		}
		last = i
		n++
	}
	if n < 2 {
		return nil
	}
	end := start[last].AtMs + 1000/recapFPS
	// On to the next black, if there is one near.
	for i := last + 1; i < len(start) && start[i].AtMs-start[last].AtMs <= recapToBlackMs; i++ {
		if stopMs > 0 && start[i].AtMs >= stopMs {
			break
		}
		if !start[i].Black {
			continue
		}
		j := i
		for j+1 < len(start) && start[j+1].Black {
			j++
		}
		end = (start[i].AtMs + start[j].AtMs + 1000/recapFPS) / 2
		break
	}
	if end-start[first].AtMs < minRecapMs || end > maxRecapMs {
		return nil
	}
	return &Segment{Kind: Recap, StartMs: 0, EndMs: end, Signal: FromPictures}
}
