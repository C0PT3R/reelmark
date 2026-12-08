// Package reelmark finds the intros, recaps and end credits of video files.
//
// It reads these signals:
//
//   - chapters: named ones ("Opening", "Previously On", "Credits"…), and an
//     episode's short unnamed last chapter, taken as its credits;
//   - Chromaprint fingerprints of the first and last minutes of the audio,
//     compared between the episodes of a season: the stretch every episode
//     shares is the intro (at the start) or the credits (at the end);
//   - dark frames near the end, for credits, and for films, which have no
//     other episodes to compare with;
//   - names rolling up the screen at an episode's end, for credits;
//   - pictures of an episode's start seen in earlier episodes, for recaps,
//     when the caller has the season's seek-bar previews.
//
// Whatever found the credits, their start is then moved to the black after
// the story's last shot.
//
// Results are MSFP segments: a kind (intro, recap or outro) with a start
// and an end in milliseconds. What is read from a file is cached by the
// file's fingerprint (its size and three pieces of it), so a second run
// reads nothing but those pieces.
package reelmark

import "fmt"

// Kind is what a segment covers, named as MSFP names it.
type Kind string

// The kinds reelmark finds.
const (
	Intro Kind = "intro" // the opening titles or theme
	Outro Kind = "outro" // the end credits
	Recap Kind = "recap" // clips of earlier episodes, before this one starts
)

// Signal says which signal a segment came from.
type Signal string

// The signals reelmark reads.
const (
	FromChapter     Signal = "chapter"     // a named chapter
	FromChromaprint Signal = "chromaprint" // audio shared with other episodes
	FromDark        Signal = "dark"        // a run of dark frames near the end
	FromPictures    Signal = "pictures"    // pictures seen in earlier episodes
	FromRoll        Signal = "roll"        // names rolling up the screen at the end
	// FromRefine is not a signal of its own: it names the step that moves
	// a credits start to the black after the story (for measuring without
	// it).
	FromRefine Signal = "refine"
)

// Segment is one stretch of a file, as an MSFP segment, plus the signal
// that found it.
type Segment struct {
	Kind    Kind   `json:"kind"`
	StartMs int64  `json:"startMs"`
	EndMs   int64  `json:"endMs"`
	Signal  Signal `json:"signal"`
}

// String writes a segment as "intro 0:01:30.000-0:02:00.000 (chapter)".
func (s Segment) String() string {
	return fmt.Sprintf("%s %s-%s (%s)", s.Kind, Clock(s.StartMs), Clock(s.EndMs), s.Signal)
}

// Clock writes milliseconds as h:mm:ss.mmm.
func Clock(ms int64) string {
	if ms < 0 {
		return "-" + Clock(-ms)
	}
	return fmt.Sprintf("%d:%02d:%02d.%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

// Span is a stretch of time in a file, in milliseconds.
type Span struct {
	StartMs int64 `json:"startMs"`
	EndMs   int64 `json:"endMs"`
}

// Length is how long the span lasts.
func (s Span) Length() int64 { return s.EndMs - s.StartMs }
