package reelmark

import "time"

// Step names what reelmark did, for measuring it (see Measure).
type Step string

// The steps reelmark measures.
const (
	StepProbe   Step = "probe"   // ffprobe of a file
	StepHead    Step = "head"    // the head window: audio fingerprints and silences
	StepTail    Step = "tail"    // the tail window: audio fingerprints and silences
	StepDark    Step = "dark"    // the tail window's key frames, how dark each is
	StepStart   Step = "start"   // an episode's start, as pictures, for recaps
	StepCredits Step = "credits" // the frames around a credits start, to refine it
	StepRoll    Step = "roll"    // an episode's end, as pictures, for credits rolling up
	StepMatch   Step = "match"   // comparing a season's fingerprints (no file)
)

// Measure is one step done: what it read, how, and how long it took.
type Measure struct {
	Step Step
	// Path is the file read ("" for StepMatch).
	Path string
	// StartMs and LengthMs are the stretch of the file read (0, 0 for a
	// probe, a match, or a window read from the cache).
	StartMs, LengthMs int64
	// Cached says it came from the cache: nothing was decoded.
	Cached bool
	// GPU says the GPU decoded it (StepStart, StepCredits and StepRoll only).
	GPU  bool
	Took time.Duration
	Err  error
}

// measure reports m to the reader's Measure, if it has one.
func (r Reader) measure(m Measure) {
	if r.Measure != nil {
		r.Measure(m)
	}
}
