package skipspan

import "strings"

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
}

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

// Plausible lengths, in milliseconds, for each kind of segment.
const (
	minIntroMs = 10_000
	maxIntroMs = 180_000
	minOutroMs = 10_000
	maxOutroMs = 15 * 60_000
)

// chapterSegments returns the segments named by a file's chapters: the
// first intro chapter in the first half of the file, the last credits
// chapter in the second half. Chapters of implausible length are left out
// (an "Opening" that lasts ten minutes is a scene, not titles).
func chapterSegments(chapters []Chapter, durationMs int64) []Segment {
	var intro, outro *Segment
	for _, c := range chapters {
		kind, ok := ChapterKind(c.Title)
		if !ok {
			continue
		}
		s := Segment{Kind: kind, StartMs: c.StartMs, EndMs: c.EndMs, Signal: FromChapter}
		n := s.EndMs - s.StartMs
		switch {
		case kind == Intro && intro == nil && c.StartMs < durationMs/2 && n >= 5_000 && n <= 240_000:
			intro = &s
		case kind == Outro && c.StartMs > durationMs/2 && n >= minOutroMs && n <= maxOutroMs:
			outro = &s
		}
	}
	var out []Segment
	if intro != nil {
		out = append(out, *intro)
	}
	if outro != nil {
		out = append(out, *outro)
	}
	return out
}
