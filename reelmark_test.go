package reelmark

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"math/rand/v2"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestChapterKind(t *testing.T) {
	cases := map[string]Kind{
		"Opening": Intro, "OP 2": Intro, "Générique": Intro, "Intro.": Intro,
		"Ending": Outro, "End Credits": Outro, "Générique de fin": Outro, "ED1": Outro, "02. End Credits": Outro, "Open Credit Start": Intro,
		"Chapter 4 - Credits": Outro,
	}
	for title, want := range cases {
		if got, ok := ChapterKind(title); !ok || got != want {
			t.Errorf("ChapterKind(%q) = %v, %v; want %v", title, got, ok, want)
		}
	}
	for _, title := range []string{"Chapter 3", "Part A", "Preview", ""} {
		if k, ok := ChapterKind(title); ok {
			t.Errorf("ChapterKind(%q) = %v; want none", title, k)
		}
	}
}

func TestChapterSegments(t *testing.T) {
	ch := []Chapter{
		{0, 90_000, "Opening"},
		{90_000, 1_400_000, "Part A"},
		{1_400_000, 1_490_000, "Ending"},
		{1_490_000, 1_500_000, "Preview"},
	}
	got := chapterSegments(ch, 1_500_000)
	if len(got) != 2 || got[0].Kind != Intro || got[0].EndMs != 90_000 || got[1].Kind != Outro || got[1].StartMs != 1_400_000 {
		t.Errorf("got %v", got)
	}
}

// noise is a fingerprint of n random frames.
func noise(r *rand.Rand, n int) []uint32 {
	p := make([]uint32, n)
	for i := range p {
		p[i] = r.Uint32()
	}
	return p
}

func TestSharedRuns(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	theme := noise(r, 400)
	// a: 100 frames of its own, the theme, 200 more. b: 250 of its own,
	// the theme with a few bits flipped, 50 more.
	a := append(append(noise(r, 100), theme...), noise(r, 200)...)
	noisy := make([]uint32, len(theme))
	for i, f := range theme {
		noisy[i] = f ^ 0b101 // two bits differ
	}
	b := append(append(noise(r, 250), noisy...), noise(r, 50)...)
	runs := Matching{}.SharedRuns(a, b, 80)
	if len(runs) != 1 {
		t.Fatalf("got %d runs: %v", len(runs), runs)
	}
	got := runs[0]
	if got.A0 != 100 || got.A1 != 500 || got.B0 != 250 || got.B1 != 650 {
		t.Errorf("got %+v", got)
	}
}

func TestSharedRunsSkipsSilence(t *testing.T) {
	quiet := make([]uint32, 300) // silence: the same frame over and over
	if runs := (Matching{}).SharedRuns(quiet, quiet, 80); len(runs) != 0 {
		t.Errorf("silence matched: %v", runs)
	}
}

func TestBestCluster(t *testing.T) {
	c := []Span{{60_000, 90_000}, {61_000, 91_000}, {59_000, 90_500}, {300_000, 330_000}}
	got := bestCluster(c, 2)
	if got == nil || got.StartMs != 60_000 || got.EndMs != 90_500 {
		t.Errorf("got %v", got)
	}
	if bestCluster(c[3:], 2) != nil {
		t.Error("one vote won where two are needed")
	}
}

func TestDarkCredits(t *testing.T) {
	w := &Window{}
	// Bright until 1,400 s, then dark key frames every 4 s to the end
	// (1,500 s), with one bright frame among them.
	for at := int64(1_300_000); at < 1_500_000; at += 4_000 {
		d := 3
		if at >= 1_400_000 && at != 1_440_000 {
			d = 97
		}
		w.Frames = append(w.Frames, Frame{AtMs: at, Dark: d})
	}
	s := darkCredits(w, 1_500_000)
	if s == nil || s.StartMs != 1_398_000 || s.EndMs != 1_500_000 {
		t.Errorf("got %v", s)
	}
}

func TestChapterSegmentsRecap(t *testing.T) {
	ch := []Chapter{
		{1_000, 14_000, "1. Studio Logo"},
		{14_000, 149_000, "3. Previously On"},
		{149_000, 255_000, "4. Opening Credits"},
		{255_000, 2_900_000, "5. Scene"},
		{2_900_000, 3_000_000, "Générique"},
	}
	got := chapterSegments(ch, 3_000_000)
	want := []Segment{
		{Recap, 0, 149_000, FromChapter},
		{Intro, 149_000, 255_000, FromChapter},
		{Outro, 2_900_000, 3_000_000, FromChapter},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got %v, want %v", got[i], want[i])
		}
	}
	// A film's last story chapter called "Ending" is not credits.
	film := []Chapter{{0, 11_400_000, "Caribou Sacrifice"}, {11_400_000, 11_760_000, "Ending"}}
	if got := chapterSegments(film, 11_760_000); len(got) != 0 {
		t.Errorf("film: got %v", got)
	}
}

func TestCreditsStart(t *testing.T) {
	// Story to 10 s, black 10-12 s, names on black from 12 s, black
	// between names at 15 s; credits were found at 16 s.
	var f []Frame
	for at := int64(5_000); at < 20_000; at += 250 {
		d := 40 // story
		switch {
		case at >= 10_000 && at < 12_000, at >= 15_000 && at < 15_500:
			d = 100
		case at >= 12_000:
			d = 98
		}
		f = append(f, Frame{AtMs: at, Dark: d})
	}
	if got := creditsStart(f, 16_000); got < 10_500 || got > 11_500 {
		t.Errorf("creditsStart = %d, want about 11000", got)
	}
	// A night scene (dark, not black) before the black stays story.
	for i := range f {
		if f[i].AtMs < 10_000 {
			f[i].Dark = 90
		}
	}
	if got := creditsStart(f, 16_000); got < 10_500 || got > 11_500 {
		t.Errorf("after a night scene: creditsStart = %d, want about 11000", got)
	}
	// No black near: unchanged.
	if got := creditsStart(f[:10], 16_000); got != 16_000 {
		t.Errorf("no black: got %d", got)
	}
}

func TestBestClusterPrefersTitles(t *testing.T) {
	// Every episode shares a 28 s prologue; most share 90 s of titles.
	var c []Span
	for i := 0; i < 9; i++ {
		c = append(c, Span{0, 28_000})
	}
	for i := 0; i < 7; i++ {
		c = append(c, Span{143_000 + int64(i)*100, 233_000})
	}
	got := bestCluster(c, 2)
	if got == nil || got.StartMs < 140_000 {
		t.Errorf("got %v, want the titles", got)
	}
}

func TestHashPicture(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	grey := make([]byte, 72)
	img := image.NewGray(image.Rect(0, 0, 90, 80))
	for i := range grey {
		grey[i] = byte(r.IntN(256))
	}
	for y := 0; y < 80; y++ {
		for x := 0; x < 90; x++ {
			img.SetGray(x, y, color.Gray{grey[(y/10)*9+x/10]})
		}
	}
	if a, b := HashPicture(img), hashGrey(grey); a != b {
		t.Errorf("HashPicture %x, hashGrey %x", a, b)
	}
}

func TestRecapFromPictures(t *testing.T) {
	// 4 pictures a second for 3 minutes; seen before: a few between 2 s
	// and 50 s, one at 120 s (a flashback later on).
	var start []Picture
	for at := int64(0); at < 180_000; at += 250 {
		start = append(start, Picture{AtMs: at})
	}
	seen := make([]bool, len(start))
	for _, at := range []int64{2_000, 9_000, 23_000, 31_000, 49_000, 120_000} {
		seen[at/250] = true
	}
	got := recapFromPictures(start, seen, 0)
	if got == nil || got.StartMs != 0 || got.EndMs != 49_250 {
		t.Errorf("got %v", got)
	}
	// One picture alone is no recap.
	one := make([]bool, len(start))
	one[8] = true
	if got := recapFromPictures(start, one, 0); got != nil {
		t.Errorf("one picture: got %v", got)
	}
}

// frames4 makes frames 4 a second from 0 with the given darkness and mean
// brightness for each second.
func frames4(secs []struct {
	dark  int
	mean  float64
	grain bool
}) []Frame {
	var f []Frame
	for s, x := range secs {
		for q := 0; q < 4; q++ {
			m := x.mean
			if x.grain {
				m += float64(q%2) * 0.05
			}
			f = append(f, Frame{AtMs: int64(s*1000 + q*250), Dark: x.dark, Mean: m})
		}
	}
	return f
}

func TestNamesBefore(t *testing.T) {
	type sec = struct {
		dark  int
		mean  float64
		grain bool
	}
	var secs []sec
	for i := 0; i < 10; i++ { // a dark, still shot of the story: grain
		secs = append(secs, sec{92, 12, true})
	}
	secs = append(secs, sec{100, 2, false}, sec{100, 2, false}) // black 10-12 s
	for i := 0; i < 8; i++ {                                    // names 12-20 s, a card a second
		secs = append(secs, sec{96, 4 + float64(i%3), false})
	}
	for i := 0; i < 12; i++ { // studio logos 20-32 s, bright
		secs = append(secs, sec{10, 120, true})
	}
	for i := 0; i < 6; i++ { // more names 32-38 s: where the music was found
		secs = append(secs, sec{95, 5, false})
	}
	f := frames4(secs)
	got := namesBefore(f, 35_000)
	if got < 10_000 || got > 12_000 {
		t.Errorf("namesBefore = %d, want the black at 10-12 s", got)
	}
}

// Reading a clip: the head window for its audio only, the tail with its
// key frames (for dark credits), and every step measured, decoded or from
// the cache. Skipped without ffmpeg.
func TestRead(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	path := filepath.Join(t.TempDir(), "clip.mkv")
	make := exec.Command("ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=s=320x180:r=10", "-f", "lavfi", "-i", "sine=f=440:r=44100",
		"-t", "60", "-g", "20", "-c:v", "libx264", "-c:a", "aac", path)
	if out, err := make.CombinedOutput(); err != nil {
		t.Fatalf("making a clip: %v: %s", err, out)
	}
	var steps []Measure
	r := Reader{CacheDir: t.TempDir(), Measure: func(m Measure) { steps = append(steps, m) }}
	m, err := r.Read(context.Background(), path, Windows{HeadMs: 20_000, TailMs: 20_000})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Head.Prints) == 0 || len(m.Head.Frames) != 0 {
		t.Errorf("head: %d prints, %d frames", len(m.Head.Prints), len(m.Head.Frames))
	}
	if len(m.Tail.Prints) == 0 || len(m.Tail.Frames) != 0 {
		t.Errorf("tail: %d prints, %d frames", len(m.Tail.Prints), len(m.Tail.Frames))
	}

	// The tail's key frames, read when needed, are those the tail's one
	// read of audio and video gave before.
	ctx := context.Background()
	if err := r.darkFrames(ctx, m); err != nil {
		t.Fatal(err)
	}
	p, err := r.Tools.ReadProbe(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	both, err := r.Tools.ReadWindow(ctx, path, p, m.Tail.StartMs, m.Tail.LengthMs)
	if err != nil {
		t.Fatal(err)
	}
	if len(both.Frames) == 0 || !slices.Equal(m.Tail.Frames, both.Frames) {
		t.Errorf("dark frames\n%v\nwant\n%v", m.Tail.Frames, both.Frames)
	}

	// Measured: a probe, both windows and the key frames decoded, then the
	// same from the cache (frames already there aren't read again); an
	// episode's start and a credits look likewise.
	m, err = r.Read(ctx, path, Windows{HeadMs: 20_000, TailMs: 20_000})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.darkFrames(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(m.Tail.Frames, both.Frames) {
		t.Errorf("cached dark frames %v", m.Tail.Frames)
	}
	for range 2 {
		if _, err := r.ReadStart(ctx, path, 30_000); err != nil {
			t.Fatal(err)
		}
		if _, err := r.ReadFrames(ctx, path, 40_000, 10_000); err != nil {
			t.Fatal(err)
		}
	}
	// A credits look that moved decodes only the block it lacks, and
	// gives what one read of the whole stretch gives.
	moved, err := r.ReadFrames(ctx, path, 20_000, 40_000)
	if err != nil {
		t.Fatal(err)
	}
	once, err := Reader{}.ReadFrames(ctx, path, 20_000, 40_000)
	if err != nil {
		t.Fatal(err)
	}
	if len(once) != 160 || !slices.Equal(moved, once) || moved[0].AtMs != 20_000 {
		t.Errorf("moved credits look: %d frames, %d in one read", len(moved), len(once))
	}
	var got []string
	for _, s := range steps {
		// In whole seconds: the clip's audio runs a few milliseconds over.
		got = append(got, fmt.Sprintf("%s %d+%d cached=%v", s.Step, s.StartMs/1000, s.LengthMs/1000, s.Cached))
		if s.Err != nil || !s.Cached && s.Step != StepProbe && s.Took <= 0 || s.Path != path {
			t.Errorf("%+v", s)
		}
	}
	want := []string{"probe 0+0 cached=false", "head 0+20 cached=false", "tail 40+20 cached=false",
		"dark 40+20 cached=false",
		"head 0+0 cached=true", "tail 0+0 cached=true", "dark 40+20 cached=true",
		"start 0+30 cached=false", "credits 30+30 cached=false",
		"start 0+30 cached=true", "credits 40+10 cached=true",
		"credits 0+30 cached=false"}
	if !slices.Equal(got, want) {
		t.Errorf("measured\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The caller's key frames serve the tail when it has them (nothing is
// decoded); without, the reader decodes them.
func TestDarkFromCaller(t *testing.T) {
	var steps []Measure
	a := Analyser{
		Reader: Reader{Tools: Tools{FFmpeg: "/nonexistent"}, Measure: func(m Measure) { steps = append(steps, m) }},
		Dark: func(path string) []Frame {
			if path == "none" {
				return nil
			}
			return []Frame{{AtMs: 10_000, Dark: 1}, {AtMs: 50_000, Dark: 2}, {AtMs: 60_000, Dark: 3}}
		},
	}
	m := &Media{Path: "a", Probe: Probe{DurationMs: 60_000, HasVideo: true}, Tail: &Window{StartMs: 40_000, LengthMs: 20_000}}
	if err := a.darkFrames(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if want := []Frame{{AtMs: 50_000, Dark: 2}, {AtMs: 60_000, Dark: 3}}; !slices.Equal(m.Tail.Frames, want) {
		t.Errorf("frames %v", m.Tail.Frames)
	}
	if len(steps) != 1 || steps[0].Step != StepDark || !steps[0].Cached {
		t.Errorf("measured %+v", steps)
	}
	m = &Media{Path: "none", Probe: Probe{DurationMs: 60_000, HasVideo: true}, Tail: &Window{StartMs: 40_000, LengthMs: 20_000}}
	if err := a.darkFrames(context.Background(), m); err == nil {
		t.Error("no frames of the caller's: the reader should have decoded (and failed)")
	}
}

// An episode's unnamed last chapter, short and running to the end, is its
// credits: titled by a timecode, a number or "Chapter N", or not at all.
// Named, long, short, early or not at the end, it is not.
func TestUnnamedCredits(t *testing.T) {
	const d = 1_409_000
	episode := func(last string, start, end int64) []Chapter {
		return []Chapter{{0, 58_000, "00:00:00.000"}, {58_000, start, "00:00:58.058"}, {start, end, last}}
	}
	for _, title := range []string{"00:23:12.391", "", "Chapter 04", "chapitre 3", "4"} {
		s := unnamedCredits(episode(title, 1_392_000, d), d)
		if s == nil || s.Kind != Outro || s.StartMs != 1_392_000 || s.EndMs != d {
			t.Errorf("%q: %+v", title, s)
		}
	}
	for name, ch := range map[string][]Chapter{
		"named":          episode("The Fight", 1_392_000, d),
		"too short":      episode("Chapter 04", 1_404_000, d),
		"too long":       episode("Chapter 04", 1_200_000, d),
		"not at the end": episode("Chapter 04", 1_380_000, d-10_000),
		"one chapter":    {{0, d, ""}},
	} {
		if s := unnamedCredits(ch, d); s != nil {
			t.Errorf("%s: %+v", name, s)
		}
	}
}

// A short stretch shared at the very start is a sting, not an intro (an
// episode without titles had its first 10 s marked); a long one there, or
// a short one later, is an intro.
func TestSharedIntro(t *testing.T) {
	for _, c := range []struct {
		v    *Span
		want bool
	}{
		{nil, false},
		{&Span{0, 10_031}, false},
		{&Span{1_000, 15_000}, false},
		{&Span{0, 89_000}, true},
		{&Span{10_403, 99_815}, true},
		{&Span{30_000, 42_000}, true},
	} {
		s := sharedIntro(c.v)
		if (s != nil) != c.want || s != nil && (s.StartMs != c.v.StartMs || s.EndMs != c.v.EndMs || s.Signal != FromChromaprint) {
			t.Errorf("%v: %+v", c.v, s)
		}
	}
}
