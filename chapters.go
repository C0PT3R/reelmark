package reelmark

import (
	"regexp"
	"strings"
)

// Chapter is one chapter of a file, as its header names it.
type Chapter struct {
	StartMs int64  `json:"startMs"`
	EndMs   int64  `json:"endMs"`
	Title   string `json:"title"`
}

// chapterNames maps a chapter's normalised title (see normalTitle) to the
// kind of segment it is. It is open: a name missing here is simply not a
// segment. Several languages are listed, since release groups and disc
// authors name chapters in theirs.
var chapterNames = map[string]Kind{
	// English
	"intro": Intro, "introduction": Intro, "opening": Intro, "op": Intro,
	"opening credits": Intro, "opening titles": Intro, "opening theme": Intro,
	"opening song": Intro, "title sequence": Intro, "main titles": Intro,
	"main title": Intro, "theme song": Intro, "intro song": Intro,
	"ending": Outro, "ed": Outro, "credits": Outro, "end credits": Outro,
	"closing credits": Outro, "ending credits": Outro, "end titles": Outro,
	"ending theme": Outro, "ending song": Outro, "outro": Outro,
	"opening credits, title sequence": Intro,
	// Marker chapters: one starts where the titles start and lasts until
	// the next marker.
	"open credit start": Intro, "opencreditstart": Intro, "intro start": Intro,
	"credits start": Outro, "end credits start": Outro,
	// French
	"generique": Intro, "generique de debut": Intro, "generique d'ouverture": Intro,
	"generique de fin": Outro,
	// German
	"vorspann": Intro, "abspann": Outro,
	// Spanish and Portuguese
	"apertura": Intro, "abertura": Intro, "creditos": Outro,
	"creditos finales": Outro, "creditos finais": Outro,
	// Italian
	"sigla": Intro, "sigla iniziale": Intro, "sigla finale": Outro, "titoli di coda": Outro,
	// Japanese
	"オープニング": Intro, "エンディング": Outro,
	// Recaps, in several languages
	"previously on": Recap, "previously": Recap, "recap": Recap, "last time on": Recap,
	"precedemment": Recap, "precedemment dans": Recap, "was bisher geschah": Recap,
	"bisher": Recap, "anteriormente": Recap, "anteriormente en": Recap,
	"nelle puntate precedenti": Recap,
}

// eitherEnd are names used for both the opening and the end titles
// ("Générique", "Credits"): the chapter's place in the file decides.
var eitherEnd = map[string]bool{"generique": true, "credits": true}

// normalTitle lowers a chapter title, drops accents, a leading number
// ("02. End Credits") and a trailing one ("Opening 2", "ED1"), and trims
// punctuation around it, so that "Générique de fin." and
// "generique de fin" are the same name.
func normalTitle(title string) string {
	t := strings.TrimSpace(unaccent.Replace(strings.ToLower(title)))
	// "Chapter 4 - Credits", "Part 3: End Credits": the name is the last
	// part.
	for _, sep := range []string{" - ", " – ", ": "} {
		if i := strings.LastIndex(t, sep); i >= 0 {
			t = t[i+len(sep):]
		}
	}
	if rest := strings.TrimLeft(t, "0123456789"); rest != t {
		if r := strings.TrimLeft(rest, ".)-: "); r != rest {
			t = r // the number was a numbering ("02. ", "3) "), not a name
		}
	}
	t = strings.TrimRight(t, "0123456789 .:-_#")
	return strings.Trim(t, " .:-_#()[]\"'")
}

// unaccent drops the accents of the letters the names above use.
var unaccent = strings.NewReplacer(
	"à", "a", "á", "a", "â", "a", "ä", "a", "ã", "a",
	"è", "e", "é", "e", "ê", "e", "ë", "e",
	"ì", "i", "í", "i", "î", "i", "ï", "i",
	"ò", "o", "ó", "o", "ô", "o", "ö", "o", "õ", "o",
	"ù", "u", "ú", "u", "û", "u", "ü", "u", "ç", "c", "ñ", "n",
)

// ChapterKind says which kind of segment a chapter title names, if any.
func ChapterKind(title string) (Kind, bool) {
	k, ok := chapterNames[normalTitle(title)]
	return k, ok
}

// storyNames are credits names that a long file's chapters also use for
// the last part of the story (a film's "Ending"); in files longer than
// storyNamesMs they are not taken.
var storyNames = map[string]bool{"ending": true}

const storyNamesMs = 70 * 60_000

// chapterKindAt is ChapterKind for a chapter starting at startMs in a file
// lasting durationMs: a name used at both ends is an intro in the first
// half and credits in the second.
func chapterKindAt(title string, startMs, durationMs int64) (Kind, bool) {
	k, ok := ChapterKind(title)
	if ok && storyNames[normalTitle(title)] && durationMs > storyNamesMs {
		return "", false
	}
	if ok && eitherEnd[normalTitle(title)] {
		if startMs < durationMs/2 {
			return Intro, true
		}
		return Outro, true
	}
	return k, ok
}

// Plausible lengths, in milliseconds, for each kind of segment.
const (
	minRecapMs = 10_000
	maxRecapMs = 5 * 60_000
	// recapLogoMs: a recap chapter that starts within this starts at 0
	// (what comes before it is a studio logo or black).
	recapLogoMs = 30_000
	minIntroMs  = 10_000
	maxIntroMs  = 180_000
	minOutroMs  = 10_000
	maxOutroMs  = 15 * 60_000
)

// chapterSegments returns the segments named by a file's chapters: the
// first recap and intro chapters in the first half of the file, the last
// credits chapter in the second half. Chapters of implausible length are
// left out (an "Opening" that lasts ten minutes is a scene, not titles).
// A recap chapter that starts within recapLogoMs starts at 0: what comes
// before it is logos.
func chapterSegments(chapters []Chapter, durationMs int64) []Segment {
	var recap, intro, outro *Segment
	for _, c := range chapters {
		kind, ok := chapterKindAt(c.Title, c.StartMs, durationMs)
		if !ok {
			continue
		}
		s := Segment{Kind: kind, StartMs: c.StartMs, EndMs: c.EndMs, Signal: FromChapter}
		n := s.EndMs - s.StartMs
		switch {
		case kind == Recap && recap == nil && c.StartMs < recapLogoMs && n >= minRecapMs && n <= maxRecapMs:
			s.StartMs = 0
			recap = &s
		case kind == Intro && intro == nil && c.StartMs < durationMs/2 && n >= 5_000 && n <= 240_000:
			intro = &s
		case kind == Outro && c.StartMs > durationMs/2 && n >= minOutroMs && n <= maxOutroMs:
			outro = &s
		}
	}
	return segments(recap, intro, outro)
}

// An episode's last chapter left unnamed (no title, a timecode, a bare
// number, "Chapter 4") that is short and runs to the end is its credits:
// releases that cut chapters without naming them put one on the credits
// card. Films are left out: their credits are longer, and a short last
// chapter there is more likely a scene after them.
var unnamedTitle = regexp.MustCompile(`^(?i)((chapter|chapitre|kapitel|cap[ií]tulo|capitolo|ch\.?)\s*)?[0-9][0-9:.,\s]*$`)

const (
	maxUnnamedCreditsMs = 2 * 60_000
	// unnamedEndMs: the last chapter ends this close to the file's end.
	unnamedEndMs = 2_000
)

// unnamedCredits is an episode's unnamed last chapter as credits (see
// unnamedTitle), or nil.
func unnamedCredits(chapters []Chapter, durationMs int64) *Segment {
	if len(chapters) < 2 {
		return nil
	}
	c := chapters[len(chapters)-1]
	t := strings.TrimSpace(c.Title)
	n := c.EndMs - c.StartMs
	if t != "" && !unnamedTitle.MatchString(t) || c.StartMs <= durationMs/2 || durationMs-c.EndMs > unnamedEndMs ||
		n < minOutroMs || n > maxUnnamedCreditsMs {
		return nil
	}
	return &Segment{Kind: Outro, StartMs: c.StartMs, EndMs: durationMs, Signal: FromChapter}
}
