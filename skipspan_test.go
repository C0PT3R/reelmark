package skipspan

import (
	"math/rand/v2"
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
