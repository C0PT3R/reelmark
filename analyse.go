package reelmark

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// DetectionVersion changes when what reelmark finds of the same files
// changes (a signal added, a threshold moved), so that a caller keeping
// its marks marks the files again.
const DetectionVersion = 2

// Analyser finds segments. The zero value works: no cache, ffmpeg from the
// PATH, default windows and matching.
type Analyser struct {
	Reader   Reader
	Matching Matching
	// Episode and Film are the windows read at each end of an episode and
	// a film (zero: EpisodeWindows, FilmWindows).
	Episode, Film Windows
	// Signals, when set, limits which signals are used (for measuring each
	// on its own); nil uses them all.
	Signals map[Signal]bool
	// Progress, when set, is called after each file is read.
	Progress func(path string, err error)
	// Pictures, when set, gives the pictures the caller already has of an
	// episode (its seek-bar previews), hashed with HashPicture, in time
	// order; nil when it has none. Recaps are found by picture only with
	// them.
	Pictures func(path string) []Picture
	// Dark, when set, gives the darkness of a file's key frames the caller
	// already has (measured as reelmark measures them, see KeyFrameFilter),
	// over the whole file, in time order; nil when it has none. The tail's
	// key frames are decoded only without them.
	Dark func(path string) []Frame
}

// recapEarlier is how many episodes before one a recap is looked for in.
const recapEarlier = 5

// Result is what was found in one file.
type Result struct {
	Path     string    `json:"path"`
	Segments []Segment `json:"segments"`
	// Err is why the file couldn't be read, or why a later step failed
	// (dark frames, the credits roll, the credits' start, a recap's
	// pictures): its Segments are then what was found without it, not a
	// finished marking.
	Err error `json:"-"`
	// Media is what was read of the file (nil if it couldn't be).
	Media *Media `json:"-"`
}

func (a Analyser) use(s Signal) bool { return a.Signals == nil || a.Signals[s] }

func (a Analyser) episodeWindows() Windows {
	if a.Episode == (Windows{}) {
		return EpisodeWindows
	}
	return a.Episode
}

func (a Analyser) filmWindows() Windows {
	if a.Film == (Windows{}) {
		return FilmWindows
	}
	return a.Film
}

// readAll reads files one at a time (one ffmpeg at a time keeps the load
// low), noting errors in the results.
func (a Analyser) readAll(ctx context.Context, paths []string, w Windows) []Result {
	results := make([]Result, len(paths))
	for i, p := range paths {
		m, err := a.Reader.Read(ctx, p, w)
		results[i] = Result{Path: p, Media: m, Err: err}
		if a.Progress != nil {
			a.Progress(p, err)
		}
	}
	return results
}

// AnalyseSeason finds the intros and credits of a season's episodes. The
// more episodes, the better the comparison: two are the least it can work
// with; a whole season is best.
func (a Analyser) AnalyseSeason(ctx context.Context, paths []string) []Result {
	results := a.readAll(ctx, paths, a.episodeWindows())

	// The windows of the files that could be read, in order.
	var heads, tails []*Window
	var owners []int
	for i, r := range results {
		if r.Err == nil {
			heads = append(heads, r.Media.Head)
			tails = append(tails, r.Media.Tail)
			owners = append(owners, i)
		}
	}
	introVotes := make([]*Span, len(heads))
	outroVotes := make([]*Span, len(tails))
	headCands := make([][]Span, len(heads))
	if a.use(FromChromaprint) {
		began := time.Now()
		introVotes, headCands = a.vote(heads, minIntroMs, maxIntroMs)
		outroVotes, _ = a.vote(tails, minOutroMs, maxOutroMs)
		a.Reader.measure(Measure{Step: StepMatch, Took: time.Since(began)})
	}
	for k, i := range owners {
		m := results[i].Media
		var failed error
		fail := func(step string, err error) {
			if err != nil && failed == nil {
				failed = fmt.Errorf("reelmark: %s: %w", step, err)
			}
		}
		var recap, intro, outro *Segment
		if a.use(FromChapter) {
			for _, s := range chapterSegments(m.Probe.Chapters, m.Probe.DurationMs) {
				switch s.Kind {
				case Recap:
					recap = &s
				case Intro:
					intro = &s
				default:
					outro = &s
				}
			}
		}
		if intro == nil {
			intro = sharedIntro(introVotes[k])
		}
		if outro == nil && outroVotes[k] != nil {
			v := outroVotes[k]
			end := v.EndMs
			// Credits shared up to creditsTailMs from the end run to it:
			// what follows is studio logos (an anime's sketch and
			// next-episode preview last longer).
			if runsToEnd(m.Tail, end, m.Probe.DurationMs) {
				end = m.Probe.DurationMs
			}
			if v.StartMs > m.Probe.DurationMs/2 && m.Probe.DurationMs-end <= creditsFarMs {
				outro = &Segment{Kind: Outro, StartMs: v.StartMs, EndMs: end, Signal: FromChromaprint}
			}
		}
		if outro == nil && a.use(FromChapter) {
			outro = unnamedCredits(m.Probe.Chapters, m.Probe.DurationMs)
		}
		if outro == nil && a.use(FromDark) {
			err := a.darkFrames(ctx, m)
			fail("dark frames", err)
			if err == nil {
				outro = darkCredits(m.Tail, m.Probe.DurationMs)
			}
		}
		if outro == nil && a.use(FromRoll) {
			var err error
			outro, err = a.roll(ctx, m)
			fail("credits roll", err)
		}
		if recap == nil && a.Pictures != nil && a.use(FromPictures) {
			var err error
			recap, err = a.pictureRecap(ctx, results, owners[:k], m, intro)
			fail("recap pictures", err)
		}
		var opening *Segment
		if a.use(FromChromaprint) {
			opening = openingBefore(headCands[k], intro, recap, len(heads))
		}
		fail("credits' start", a.refineOutro(ctx, m.Path, outro))
		results[i].Segments = segments(recap, opening, intro, outro)
		results[i].Err = failed
	}
	return results
}

// AnalyseFilm finds a film's credits: from its chapters, or from the dark
// frames at its end. A film has no other episode to compare with, so its
// intro is found only when a chapter names it.
func (a Analyser) AnalyseFilm(ctx context.Context, path string) Result {
	r := a.readAll(ctx, []string{path}, a.filmWindows())[0]
	if r.Err != nil {
		return r
	}
	m := r.Media
	var intro, outro *Segment
	if a.use(FromChapter) {
		for _, s := range chapterSegments(m.Probe.Chapters, m.Probe.DurationMs) {
			switch s.Kind {
			case Intro:
				intro = &s
			case Outro:
				outro = &s
			}
		}
	}
	if outro == nil && a.use(FromDark) {
		if err := a.darkFrames(ctx, m); err != nil {
			r.Err = fmt.Errorf("reelmark: dark frames: %w", err)
		} else {
			outro = darkCredits(m.Tail, m.Probe.DurationMs)
		}
	}
	if err := a.refineOutro(ctx, m.Path, outro); err != nil && r.Err == nil {
		r.Err = fmt.Errorf("reelmark: credits' start: %w", err)
	}
	r.Segments = segments(intro, outro)
	return r
}

func segments(found ...*Segment) []Segment {
	out := []Segment{}
	for _, s := range found {
		if s != nil {
			out = append(out, *s)
		}
	}
	return out
}

// vote compares every pair of windows and returns, for each window, the
// stretch most other windows share with it (nil when none does). Each pair
// that shares a stretch of plausible length gives each side one vote for
// it; votes for the same stretch (see sameStretch) add up, and the stretch with the most wins. With three windows or fewer
// one vote is enough; with more, two are needed, so a stretch two
// episodes happen to share (a song, a flashback) doesn't count.
func (a Analyser) vote(ws []*Window, minMs, maxMs int64) ([]*Span, [][]Span) {
	n := len(ws)
	cands := make([][]Span, n)
	minFrames := int(float64(minMs) / FrameMs)
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if ws[i] == nil || ws[j] == nil {
				continue
			}
			for _, r := range a.Matching.SharedRuns(ws[i].Prints, ws[j].Prints, minFrames) {
				si := Span{ws[i].Time(r.A0), ws[i].Time(r.A1)}
				sj := Span{ws[j].Time(r.B0), ws[j].Time(r.B1)}
				if si.Length() > maxMs {
					continue
				}
				cands[i] = append(cands[i], si)
				cands[j] = append(cands[j], sj)
			}
		}
	}
	need := 1
	if n > 3 {
		need = 2
	}
	out := make([]*Span, n)
	for i, c := range cands {
		out[i] = bestCluster(c, need)
	}
	return out, cands
}

// A short stretch shared at the very start of episodes is a sting or a
// logo every episode opens with, not an intro: shorter than stingMaxMs
// and starting within stingStartMs. Episodes without titles had it taken
// as theirs.
const (
	stingMaxMs   = 20_000
	stingStartMs = 2_000
)

// sharedIntro is the intro an episode's shared stretch (its vote, see
// vote) gives, or nil: none, or a sting at its very start.
func sharedIntro(v *Span) *Segment {
	if v == nil || v.StartMs < stingStartMs && v.Length() < stingMaxMs {
		return nil
	}
	return &Segment{Kind: Intro, StartMs: v.StartMs, EndMs: v.EndMs, Signal: FromChromaprint}
}

// Openings every episode repeats before its titles (a narrated prologue,
// a series' spoken introduction) are a second intro: shared by at least
// half the other episodes, starting within openingStartMs of the start
// and ending before the titles (and outside a recap).
const openingStartMs = 15_000

// openingBefore finds such an opening among an episode's shared stretches
// (its votes, see vote), given its intro and recap; nil when there is
// none. n is the number of episodes compared.
func openingBefore(cands []Span, intro, recap *Segment, n int) *Segment {
	if intro == nil || n < 4 {
		return nil
	}
	var best *Span
	votes := 0
	for _, x := range cands {
		if x.StartMs > openingStartMs || x.EndMs > intro.StartMs || x.Length() < minIntroMs {
			continue
		}
		var agree []Span
		for _, y := range cands {
			if sameStretch(x, y) {
				agree = append(agree, y)
			}
		}
		if len(agree) > votes {
			s := spanOf(agree)
			best, votes = &s, len(agree)
		}
	}
	if best == nil || 2*votes < n-1 {
		return nil
	}
	if recap != nil && best.StartMs < recap.EndMs && recap.StartMs < best.EndMs {
		return nil
	}
	start := best.StartMs
	if start < 5_000 {
		start = 0 // a logo or black before it
	}
	return &Segment{Kind: Intro, StartMs: start, EndMs: best.EndMs, Signal: FromChromaprint}
}

// bestCluster picks the stretch most candidates agree on and returns the
// median of their boundaries, or nil if fewer than need agree. A stretch
// at least twice as long that at least half as many agree on wins over
// it: a season can share a short prologue and its titles, and the titles
// are the longer.
func bestCluster(c []Span, need int) *Span {
	var groups [][]Span
	for _, x := range c {
		var agree []Span
		for _, y := range c {
			if sameStretch(x, y) {
				agree = append(agree, y)
			}
		}
		groups = append(groups, agree)
	}
	var best []Span
	for _, g := range groups {
		if len(g) > len(best) || len(g) == len(best) && len(best) > 0 && spanOf(g).Length() > spanOf(best).Length() {
			best = g
		}
	}
	if len(best) < need {
		return nil
	}
	for _, g := range groups {
		if len(g) >= need && 2*len(g) >= len(best) && spanOf(g).Length() >= 2*spanOf(best).Length() {
			best = g
		}
	}
	s := spanOf(best)
	return &s
}

// spanOf is the median of a group of spans' boundaries.
func spanOf(best []Span) Span {
	starts := make([]int64, len(best))
	ends := make([]int64, len(best))
	for i, s := range best {
		starts[i], ends[i] = s.StartMs, s.EndMs
	}
	return Span{median(starts), median(ends)}
}

// sameStretch says whether two votes are for the same stretch: they share
// at least half of the longer one. Episodes share more or less of an
// intro (one cuts it short, another runs the music on), so the boundaries
// alone would split the votes.
func sameStretch(x, y Span) bool {
	shared := min(x.EndMs, y.EndMs) - max(x.StartMs, y.StartMs)
	return shared > 0 && 2*shared >= max(x.Length(), y.Length())
}

func median(v []int64) int64 {
	slices.Sort(v)
	return v[len(v)/2]
}

// Credits found by shared music that end close to the end of the file run
// to it when what follows is studio logos: shorter than shortTailMs, or
// shorter than creditsTailMs and mostly silent. An anime's next-episode
// preview after its ending song is longer than shortTailMs, and has sound.
const (
	shortTailMs   = 20_000
	creditsTailMs = 40_000
)

// creditsFarMs: credits found by shared music end at most this far from
// the end of the file (an anime's sketch and next-episode preview after
// its ending song last a minute or so); music shared further back is a cue
// the story repeats.
const creditsFarMs = 180_000

// runsToEnd says whether credits ending at endMs run to the end of a file
// lasting durationMs (see creditsTailMs).
func runsToEnd(w *Window, endMs, durationMs int64) bool {
	rest := durationMs - endMs
	if rest < shortTailMs {
		return true
	}
	if rest >= creditsTailMs || w == nil {
		return false
	}
	var silent int64
	for _, s := range w.Silences {
		silent += max(0, min(s.EndMs, durationMs)-max(s.StartMs, endMs))
	}
	return 2*silent >= rest
}

// Dark-credits settings: a frame is dark when this share of its pixels is
// (credits are a few lines of text on black), dim when dimPercent is (a
// crawl dense with names); credits are a run of dark key frames, dim ones
// among them, at least this long that reaches the end of the file, give or
// take a short logo.
const (
	darkPercent   = 85
	dimPercent    = 70
	minDarkMs     = 20_000
	darkFromEndMs = 45_000
	darkBrightMs  = 6_000
	// dimGapMs: dim frames longer than this between two dark stretches are
	// a dim scene, not a crawl's dense names (see darkCredits).
	dimGapMs = 30_000
	// darkBeforeMs: a dark run's start is at most this far before its
	// first dark key frame (less than refineAfterMs).
	darkBeforeMs = 6_000
)

// darkCredits finds credits as the last run of dark key frames in the tail
// window, starting on a dark one. Dim frames inside it go on with it, and a
// bright stretch up to darkBrightMs (a logo, a still).
func darkCredits(w *Window, durationMs int64) *Segment {
	if w == nil || len(w.Frames) == 0 {
		return nil
	}
	f := w.Frames
	// Walk back from the end to the last dark frame.
	end := len(f) - 1
	for end >= 0 && f[end].Dark < darkPercent {
		end--
	}
	if end < 0 || durationMs-f[end].AtMs > darkFromEndMs {
		return nil
	}
	// Back through dark frames; a short bright stretch inside (a studio
	// logo, a picture beside the names) is allowed. Dim frames link the
	// dark stretches on either side (latest first).
	type stretch struct{ from, to int }
	parts := []stretch{{end, end}}
	brightFrom, dim := int64(-1), false
	for i := end - 1; i >= 0; i-- {
		if f[i].Dark >= darkPercent {
			if dim {
				parts = append(parts, stretch{i, i})
			}
			parts[len(parts)-1].from = i
			brightFrom, dim = -1, false
			continue
		}
		if f[i].Dark >= dimPercent {
			// Neither ends the run nor starts it.
			dim = true
			continue
		}
		if brightFrom < 0 {
			brightFrom = f[i+1].AtMs
		}
		if brightFrom-f[i].AtMs > darkBrightMs {
			break
		}
	}
	// The earliest dark stretches, too short to be credits themselves and
	// a long dim stretch before the next, are a dark moment of a dim scene
	// (a night scene before the credits); a crawl's dim frames come a few
	// at a time between dark ones.
	for len(parts) > 1 {
		// The earliest group: stretches with short dim gaps between them.
		k := len(parts) - 1
		for k > 0 && f[parts[k-1].from].AtMs-f[parts[k].to].AtMs <= dimGapMs {
			k--
		}
		if k == 0 || f[parts[k].to].AtMs-f[parts[len(parts)-1].from].AtMs >= minDarkMs {
			break
		}
		parts = parts[:k]
	}
	start := parts[len(parts)-1].from
	if f[end].AtMs-f[start].AtMs < minDarkMs {
		return nil
	}
	// The run starts somewhere between the bright frame before it and its
	// first dark one (a film's key frames are up to 20 s apart): take the
	// middle, but no more than darkBeforeMs before the dark one, so that
	// refining sees it.
	at := f[start].AtMs
	if start > 0 {
		at = max((f[start-1].AtMs+f[start].AtMs)/2, at-darkBeforeMs)
	}
	return &Segment{Kind: Outro, StartMs: at, EndMs: durationMs, Signal: FromDark}
}

// pictureRecap looks for a recap at the start of m by its pictures,
// against the pictures of the episodes before it (results[before]).
func (a Analyser) pictureRecap(ctx context.Context, results []Result, before []int, m *Media, intro *Segment) (*Segment, error) {
	var earlier [][]Picture
	for j := len(before) - 1; j >= 0 && len(earlier) < recapEarlier; j-- {
		if p := a.Pictures(results[before[j]].Path); len(p) > 0 {
			earlier = append(earlier, p)
		}
	}
	if len(earlier) == 0 {
		return nil, nil
	}
	// A recap ends before the titles: the start is read up to them.
	length := int64(recapReadMs)
	if intro != nil {
		length = min(length, intro.StartMs+5_000)
	}
	start, err := a.Reader.ReadStart(ctx, m.Path, length)
	if err != nil {
		return nil, err
	}
	// The earlier episodes' own starts tell what every episode repeats at
	// its start (a prologue, a narration, logos): that is no recap.
	var starts [][]Picture
	for j := len(before) - 1; j >= 0 && len(starts) < recapEarlier; j-- {
		p, err := a.Reader.ReadStart(ctx, results[before[j]].Path, length)
		if err != nil {
			return nil, err
		}
		starts = append(starts, p)
	}
	seen := seenBefore(start, earlier)
	for i, r := range repeatedOpening(start, starts) {
		if r {
			seen[i] = false
		}
	}
	var stop int64
	if intro != nil {
		stop = intro.StartMs
	}
	return recapFromPictures(start, seen, stop), nil
}
