// Command reelmark-eval measures reelmark, and other detectors' results,
// against a key checked by eye, on a small working sample.
//
// Usage:
//
//	reelmark-eval -key key.tsv -sample sample.tsv -root /library [-cache dir]
//	              [-other name=results.tsv]... [-signals chapter,chromaprint,dark]
//	              [-previews dir] [-out disagreements.tsv]
//
// The sample lists the files to read, one per line, with a label:
//
//	episode <label> <path>   episodes with the same label are one season, compared together
//	film <label> <path>      a film, read alone
//
// The key says, for each file it judges and each kind it judges there,
// where the segments of that kind are (one line each: a file can have two
// intros, or credits in two parts around a scene), or that there is none:
//
//	<path> <kind> <start> <end> [note]   start and end in seconds (decimals allowed)
//	<path> <kind> - - [note]             checked: no segment of that kind
//
// Only the files and kinds the key names are judged; the other files of a
// season are read for the comparison only. Each of the key's segments is
// compared with the detector's segments of that kind that overlap it,
// taken together (a detector may give credits in pieces); a detector's
// segment that overlaps none of the key's is extra. An other detector's
// results (-other, repeatable) are lines of <path> <kind> <startMs>
// <endMs>. Paths are relative to -root.
//
// With -previews, recaps are looked for by picture, against pictures like
// a media server's seek-bar previews (key frames, one every 10 seconds):
// they are made with ffmpeg and kept in dir, one file of hexadecimal hashes
// per video, named after it.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/C0PT3R/reelmark"
)

// span is a segment's stretch, in milliseconds.
type span struct{ start, end int64 }

// judged is what the key says of one kind in one file: its segments, none
// for "there is none".
type judged struct {
	at   []span
	note string
}

// findings are a detector's segments: by file, by kind.
type findings map[string]map[string][]span

func (f findings) add(path, kind string, s span) {
	if f[path] == nil {
		f[path] = map[string][]span{}
	}
	f[path][kind] = append(f[path][kind], s)
}

func readKey(path string) (map[string]map[string]judged, error) {
	lines, err := readTSV(path)
	if err != nil {
		return nil, err
	}
	key := map[string]map[string]judged{}
	for n, c := range lines {
		if len(c) < 4 {
			return nil, fmt.Errorf("%s:%d: want path, kind, start, end", path, n+1)
		}
		if key[c[0]] == nil {
			key[c[0]] = map[string]judged{}
		}
		j, seen := key[c[0]][c[1]]
		if len(c) > 4 {
			j.note = strings.TrimSpace(j.note + " " + c[4])
		}
		if c[2] == "-" {
			if seen {
				return nil, fmt.Errorf("%s:%d: %s both none and some", path, n+1, c[1])
			}
		} else {
			if seen && len(j.at) == 0 {
				return nil, fmt.Errorf("%s:%d: %s both none and some", path, n+1, c[1])
			}
			s, err1 := strconv.ParseFloat(c[2], 64)
			e, err2 := strconv.ParseFloat(c[3], 64)
			if err1 != nil || err2 != nil || e <= s {
				return nil, fmt.Errorf("%s:%d: bad span %q %q", path, n+1, c[2], c[3])
			}
			j.at = append(j.at, span{int64(s * 1000), int64(e * 1000)})
		}
		key[c[0]][c[1]] = j
	}
	return key, nil
}

func readOther(path string) (findings, error) {
	lines, err := readTSV(path)
	if err != nil {
		return nil, err
	}
	f := findings{}
	for _, c := range lines {
		if len(c) < 4 {
			continue
		}
		s, _ := strconv.ParseInt(c[2], 10, 64)
		e, _ := strconv.ParseInt(c[3], 10, 64)
		f.add(c[0], c[1], span{s, e})
	}
	return f, nil
}

// readTSV reads the non-empty lines of a tab-separated file that don't
// start with #.
func readTSV(path string) ([][]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out [][]string
	for _, l := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(l) == "" || strings.HasPrefix(l, "#") {
			continue
		}
		out = append(out, strings.Split(l, "\t"))
	}
	return out, nil
}

// tally counts one detector's outcomes on one kind.
type tally struct {
	found, missed, extra, elsewhere, none int
	dStart, dEnd                          []int64 // found minus the key's, found segments only
}

// right counts the judgements a detector got right: no segment where the
// key has none, and found ones with both ends within ms.
func (t *tally) right(ms int64) int {
	n := t.none
	for i := range t.dStart {
		if abs(t.dStart[i]) <= ms && abs(t.dEnd[i]) <= ms {
			n++
		}
	}
	return n
}

func (t *tally) total() int { return t.found + t.missed + t.extra + t.elsewhere + t.none }

func (t *tally) add(o *tally) {
	t.found += o.found
	t.missed += o.missed
	t.extra += o.extra
	t.elsewhere += o.elsewhere
	t.none += o.none
	t.dStart = append(t.dStart, o.dStart...)
	t.dEnd = append(t.dEnd, o.dEnd...)
}

func (t *tally) line(name string) string {
	return fmt.Sprintf("%-14s right %3d/%-3d (1s: %3d)  found %3d  missed %3d  extra %3d  elsewhere %3d  none %3d  |Δstart| med %5.1fs p90 %5.1fs  |Δend| med %5.1fs p90 %5.1fs",
		name, t.right(3000), t.total(), t.right(1000), t.found, t.missed, t.extra, t.elsewhere, t.none,
		q(t.dStart, 0.5), q(t.dStart, 0.9), q(t.dEnd, 0.5), q(t.dEnd, 0.9))
}

func abs(v int64) int64 { return max(v, -v) }

// q is the f-quantile of the absolute values, in seconds.
func q(v []int64, f float64) float64 {
	if len(v) == 0 {
		return 0
	}
	a := make([]int64, len(v))
	for i, x := range v {
		a[i] = abs(x)
	}
	slices.Sort(a)
	return float64(a[int(f*float64(len(a)-1))]) / 1000
}

// overlaps says whether two stretches share at least half the shorter.
func overlaps(a, b span) bool {
	shared := min(a.end, b.end) - max(a.start, b.start)
	return shared > 0 && 2*shared >= min(a.end-a.start, b.end-b.start)
}

// judge compares a detector's segment with the key's, adds the outcome to
// t and says what went wrong, if anything ("" when right within 3 s).
func judge(t *tally, key, found *span) string {
	switch {
	case key == nil && found == nil:
		t.none++
	case found == nil:
		t.missed++
		return "missed"
	case key == nil:
		t.extra++
		return "extra"
	case !overlaps(*key, *found):
		t.elsewhere++
		return "elsewhere"
	default:
		t.found++
		ds, de := found.start-key.start, found.end-key.end
		t.dStart = append(t.dStart, ds)
		t.dEnd = append(t.dEnd, de)
		if abs(ds) > 3000 || abs(de) > 3000 {
			return fmt.Sprintf("off %+.1fs %+.1fs", float64(ds)/1000, float64(de)/1000)
		}
	}
	return ""
}

// outcome pairs one of the key's segments with what a detector found for
// it (nil: nothing), or a detector's segment with no key segment.
type outcome struct{ key, found *span }

// pair matches the key's segments of a kind in a file with a detector's:
// each key segment with the detector's segments overlapping it, taken
// together; the detector's left over are extra. With no segment on either
// side it is one "none".
func pair(key, found []span) []outcome {
	if len(key) == 0 && len(found) == 0 {
		return []outcome{{}}
	}
	used := make([]bool, len(found))
	var out []outcome
	for i := range key {
		k := &key[i]
		var u *span
		for j, f := range found {
			if !overlaps(*k, f) {
				continue
			}
			used[j] = true
			if u == nil {
				u = &span{f.start, f.end}
			} else {
				u.start, u.end = min(u.start, f.start), max(u.end, f.end)
			}
		}
		out = append(out, outcome{k, u})
	}
	for j := range found {
		if !used[j] {
			out = append(out, outcome{nil, &found[j]})
		}
	}
	return out
}

// others collects -other flags.
type others []string

func (o *others) String() string     { return strings.Join(*o, ",") }
func (o *others) Set(v string) error { *o = append(*o, v); return nil }

// group is what is read together: a season's episodes, or one film.
type group struct {
	film  bool
	label string
	paths []string
}

func main() {
	keyPath := flag.String("key", "", "key checked by eye (TSV)")
	samplePath := flag.String("sample", "", "sample (TSV)")
	root := flag.String("root", "", "library folder the paths are relative to")
	cache := flag.String("cache", "", "cache folder")
	out := flag.String("out", "", "disagreement list to write (TSV)")
	only := flag.String("signals", "", "signals to use, comma-separated (all if empty)")
	gpu := flag.String("gpu", "", `decode small pictures on this GPU ("cuda")`)
	previews := flag.String("previews", "", "folder of seek-bar-like picture hashes (made when missing); enables recaps by picture")
	var otherFlags others
	flag.Var(&otherFlags, "other", "another detector's results, name=file.tsv (repeatable)")
	flag.Parse()
	if *keyPath == "" || *samplePath == "" || *root == "" {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	key, err := readKey(*keyPath)
	if err != nil {
		fail(err)
	}
	sample, err := readTSV(*samplePath)
	if err != nil {
		fail(err)
	}
	detectors := []string{"reelmark"}
	results := map[string]findings{"reelmark": {}}
	for _, o := range otherFlags {
		name, file, ok := strings.Cut(o, "=")
		if !ok {
			fail(fmt.Errorf("-other %q: want name=file", o))
		}
		f, err := readOther(file)
		if err != nil {
			fail(err)
		}
		detectors = append(detectors, name)
		results[name] = f
	}

	a := reelmark.Analyser{
		Reader: reelmark.Reader{CacheDir: *cache, Tools: reelmark.Tools{GPU: *gpu}},
		Progress: func(p string, err error) {
			if err != nil {
				fmt.Fprintln(os.Stderr, "read error:", err)
			}
		},
	}
	if *previews != "" {
		a.Pictures = func(path string) []reelmark.Picture { return previewPictures(*previews, path) }
	}
	if *only != "" {
		a.Signals = map[reelmark.Signal]bool{}
		for _, s := range strings.Split(*only, ",") {
			a.Signals[reelmark.Signal(s)] = true
		}
	}

	var groups []*group
	for _, c := range sample {
		if len(c) < 3 || c[0] != "episode" && c[0] != "film" {
			continue
		}
		last := len(groups) - 1
		if c[0] == "film" || last < 0 || groups[last].label != c[1] {
			groups = append(groups, &group{film: c[0] == "film", label: c[1]})
			last++
		}
		groups[last].paths = append(groups[last].paths, filepath.Join(*root, c[2]))
	}
	labels := map[string]string{} // path read → its label
	for _, g := range groups {
		var rs []reelmark.Result
		if g.film {
			rs = []reelmark.Result{a.AnalyseFilm(ctx, g.paths[0])}
		} else {
			rs = a.AnalyseSeason(ctx, g.paths)
		}
		for _, r := range rs {
			rel, _ := filepath.Rel(*root, r.Path)
			labels[rel] = g.label
			for _, s := range r.Segments {
				results["reelmark"].add(rel, string(s.Kind), span{s.StartMs, s.EndMs})
			}
		}
	}

	var dis io.Writer = io.Discard
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fail(err)
		}
		defer f.Close()
		dis = f
		fmt.Fprintln(dis, "detector\tlabel\tpath\tkind\tproblem\tfound\tkey\tnote")
	}
	var paths []string
	for p := range key {
		if _, read := labels[p]; !read {
			fmt.Fprintln(os.Stderr, "judged but not in the sample:", p)
			continue
		}
		paths = append(paths, p)
	}
	slices.Sort(paths)
	kinds := []string{"intro", "recap", "outro"}
	for _, d := range detectors {
		byGroup := map[string]*tally{} // "series outro" → tally
		for _, p := range paths {
			g := "series"
			if strings.HasPrefix(labels[p], "film") {
				g = "film"
			}
			for _, kind := range kinds {
				j, ok := key[p][kind]
				if !ok {
					continue
				}
				t := byGroup[g+" "+kind]
				if t == nil {
					t = &tally{}
					byGroup[g+" "+kind] = t
				}
				for _, o := range pair(j.at, results[d][p][kind]) {
					if problem := judge(t, o.key, o.found); problem != "" {
						fmt.Fprintf(dis, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", d, labels[p], p, kind, problem, clock(o.found), clock(o.key), j.note)
					}
				}
			}
		}
		fmt.Printf("\n%s\n", d)
		all := &tally{}
		for _, kind := range kinds {
			k := &tally{}
			for _, g := range []string{"series", "film"} {
				if t := byGroup[g+" "+kind]; t != nil {
					k.add(t)
				}
			}
			all.add(k)
			fmt.Println("  " + k.line(kind))
		}
		for _, g := range []string{"series", "film"} {
			for _, kind := range kinds {
				if t := byGroup[g+" "+kind]; t != nil {
					fmt.Println("  " + t.line(g+" "+kind))
				}
			}
		}
		fmt.Println("  " + all.line("all"))
	}
}

func clock(s *span) string {
	if s == nil {
		return "-"
	}
	return reelmark.Clock(s.start) + "-" + reelmark.Clock(s.end)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "reelmark-eval:", err)
	os.Exit(1)
}

// previewPictures returns the pictures of a video like its seek-bar
// previews (key frames, one every 10 s), hashed, from dir or made there.
func previewPictures(dir, path string) []reelmark.Picture {
	name := filepath.Join(dir, strings.ReplaceAll(filepath.Base(path), " ", "_")+".txt")
	b, err := os.ReadFile(name)
	if err != nil {
		cmd := exec.Command("ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "4",
			"-skip_frame", "nokey", "-i", path, "-an", "-sn", "-dn", "-map", "0:v:0",
			"-vf", "fps=1/10,scale=9:8:flags=area,format=gray", "-f", "rawvideo", "-")
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "previews:", err)
			return nil
		}
		var sb strings.Builder
		raw := out.Bytes()
		for i := 0; i+72 <= len(raw); i += 72 {
			fmt.Fprintf(&sb, "%x\n", hashGrey(raw[i:i+72]))
		}
		os.MkdirAll(dir, 0o755)
		if err := os.WriteFile(name, []byte(sb.String()), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "previews:", err)
		}
		b = []byte(sb.String())
	}
	var pics []reelmark.Picture
	for i, f := range strings.Fields(string(b)) {
		h, err := strconv.ParseUint(f, 16, 64)
		if err == nil {
			pics = append(pics, reelmark.Picture{AtMs: int64(i) * 10_000, Hash: h})
		}
	}
	return pics
}

// hashGrey is reelmark's difference hash of a 9 x 8 grey picture.
func hashGrey(p []byte) uint64 {
	var h uint64
	for r := 0; r < 8; r++ {
		for c := 0; c < 8; c++ {
			h <<= 1
			if p[r*9+c] < p[r*9+c+1] {
				h |= 1
			}
		}
	}
	return h
}
