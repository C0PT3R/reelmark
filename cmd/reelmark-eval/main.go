// Command reelmark-eval measures reelmark against another detector's
// results (an answer key), on a sample of seasons and films.
//
// Usage:
//
//	reelmark-eval -key key.tsv -sample sample.tsv -root /library [-cache dir] [-signals chapter,chromaprint,dark] [-out disagreements.tsv]
//
// The key is a tab-separated file of two kinds of lines:
//
//	S <path> <type> <startMs> <endMs> <source>   a segment the key found
//	A <path> <type>                              the key looked for this type in this file
//
// where <path> is relative to -root and <type> is 0 for intros, 1 for
// credits (other types are ignored); <source> is the key's own name for
// how it found the segment. The sample lists what to measure, one line
// each, with a label that stands for it in the report:
//
//	season <label> <folder> <max episodes>
//	film <label> <file>
//
// The report names labels only; the disagreement list (-out) has the
// paths, for checking by eye.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/C0PT3R/reelmark"
)

// keySegment is one segment of the answer key.
type keySegment struct {
	kind       reelmark.Kind
	start, end int64
	source     string
}

// keyFile is what the key says of one file.
type keyFile struct {
	segments []keySegment
	analysed map[reelmark.Kind]bool
	// others are the key's segments of other types (recaps, previews),
	// named, to tell why an extra one of ours may be there.
	others []keySegment
}

// otherNames names the key's other types.
var otherNames = map[string]string{"2": "preview", "3": "recap"}

// kindOf maps the key's types to reelmark's kinds.
var kindOf = map[string]reelmark.Kind{"0": reelmark.Intro, "1": reelmark.Outro}

func readKey(path string) (map[string]*keyFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	key := map[string]*keyFile{}
	get := func(p string) *keyFile {
		k := key[p]
		if k == nil {
			k = &keyFile{analysed: map[reelmark.Kind]bool{}}
			key[p] = k
		}
		return k
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		c := strings.Split(sc.Text(), "\t")
		if len(c) < 3 {
			continue
		}
		kind, ok := kindOf[c[2]]
		if !ok {
			if name := otherNames[c[2]]; name != "" && c[0] == "S" && len(c) == 6 {
				s, _ := strconv.ParseInt(c[3], 10, 64)
				e, _ := strconv.ParseInt(c[4], 10, 64)
				get(c[1]).others = append(get(c[1]).others, keySegment{reelmark.Kind(name), s, e, c[5]})
			}
			continue
		}
		switch {
		case c[0] == "A":
			get(c[1]).analysed[kind] = true
		case c[0] == "S" && len(c) == 6:
			s, _ := strconv.ParseInt(c[3], 10, 64)
			e, _ := strconv.ParseInt(c[4], 10, 64)
			get(c[1]).segments = append(get(c[1]).segments, keySegment{kind, s, e, c[5]})
		}
	}
	return key, sc.Err()
}

// pick returns the key's segment of a kind: the first intro, the last
// credits.
func (k *keyFile) pick(kind reelmark.Kind) *keySegment {
	var out *keySegment
	for i := range k.segments {
		s := &k.segments[i]
		if s.kind != kind {
			continue
		}
		if out == nil || kind == reelmark.Intro && s.start < out.start || kind == reelmark.Outro && s.start > out.start {
			out = s
		}
	}
	return out
}

// tally counts one group's outcomes.
type tally struct {
	found, missed, extra, wrong int
	dStart, dEnd                []int64 // boundary differences of found segments, ours minus theirs
}

func (t *tally) line(name string) string {
	return fmt.Sprintf("%-26s found %3d  missed %3d  extra %3d  elsewhere %3d  |Δstart| med %5.1fs p90 %5.1fs  |Δend| med %5.1fs p90 %5.1fs  both≤3s %3.0f%%",
		name, t.found, t.missed, t.extra, t.wrong,
		q(t.dStart, 0.5), q(t.dStart, 0.9), q(t.dEnd, 0.5), q(t.dEnd, 0.9), t.within(3000))
}

// q is the q-quantile of the absolute values, in seconds.
func q(v []int64, f float64) float64 {
	if len(v) == 0 {
		return 0
	}
	a := make([]int64, len(v))
	for i, x := range v {
		a[i] = max(x, -x)
	}
	slices.Sort(a)
	return float64(a[int(f*float64(len(a)-1))]) / 1000
}

func (t *tally) within(ms int64) float64 {
	if len(t.dStart) == 0 {
		return 0
	}
	n := 0
	for i := range t.dStart {
		if max(t.dStart[i], -t.dStart[i]) <= ms && max(t.dEnd[i], -t.dEnd[i]) <= ms {
			n++
		}
	}
	return 100 * float64(n) / float64(len(t.dStart))
}

// tallies groups tallies by name, keeping the order names first came in.
type tallies struct {
	names []string
	by    map[string]*tally
}

func (ts *tallies) get(name string) *tally {
	if ts.by == nil {
		ts.by = map[string]*tally{}
	}
	t := ts.by[name]
	if t == nil {
		t = &tally{}
		ts.by[name] = t
		ts.names = append(ts.names, name)
	}
	return t
}

func (ts *tallies) print(w io.Writer, title string) {
	fmt.Fprintln(w, "\n"+title)
	for _, n := range ts.names {
		fmt.Fprintln(w, "  "+ts.by[n].line(n))
	}
}

// overlaps says whether two stretches share at least half the shorter.
func overlaps(a0, a1, b0, b1 int64) bool {
	shared := min(a1, b1) - max(a0, b0)
	return shared > 0 && 2*shared >= min(a1-a0, b1-b0)
}

func main() {
	keyPath := flag.String("key", "", "answer key (TSV)")
	samplePath := flag.String("sample", "", "sample (TSV)")
	root := flag.String("root", "", "library folder the paths are relative to")
	cache := flag.String("cache", "", "cache folder")
	out := flag.String("out", "", "disagreement list to write (TSV)")
	only := flag.String("signals", "", "signals to use, comma-separated (all if empty)")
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
	sample, err := os.ReadFile(*samplePath)
	if err != nil {
		fail(err)
	}
	a := reelmark.Analyser{
		Reader: reelmark.Reader{CacheDir: *cache},
		Progress: func(p string, err error) {
			if err != nil {
				fmt.Fprintln(os.Stderr, "read error:", err)
			}
		},
	}
	if *only != "" {
		a.Signals = map[reelmark.Signal]bool{}
		for _, s := range strings.Split(*only, ",") {
			a.Signals[reelmark.Signal(s)] = true
		}
	}
	var dis io.Writer = io.Discard
	if *out != "" {
		f, err := os.OpenFile(*out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			fail(err)
		}
		defer f.Close()
		dis = f
		fmt.Fprintln(dis, "label\tpath\tkind\tproblem\tours\ttheirs\tour signal\ttheir source")
	}

	var byLabel, bySignal, bySource, byKind tallies
	for _, line := range strings.Split(string(sample), "\n") {
		c := strings.Split(line, "\t")
		var results []reelmark.Result
		switch {
		case len(c) == 4 && c[0] == "season":
			n, _ := strconv.Atoi(c[3])
			paths := episodes(filepath.Join(*root, c[2]), *root, key, n)
			if len(paths) == 0 {
				fmt.Fprintln(os.Stderr, "no episodes for", c[1])
				continue
			}
			results = a.AnalyseSeason(ctx, paths)
		case len(c) == 3 && c[0] == "film":
			results = []reelmark.Result{a.AnalyseFilm(ctx, filepath.Join(*root, c[2]))}
		default:
			continue
		}
		label, group := c[1], c[0]
		fmt.Fprintf(os.Stderr, "%s: %d files\n", label, len(results))
		for _, r := range results {
			if r.Err != nil {
				continue
			}
			rel, _ := filepath.Rel(*root, r.Path)
			k := key[rel]
			if k == nil {
				fmt.Fprintln(os.Stderr, "not in the key:", label)
				continue
			}
			for _, kind := range []reelmark.Kind{reelmark.Intro, reelmark.Outro} {
				var ours *reelmark.Segment
				for i := range r.Segments {
					if r.Segments[i].Kind == kind {
						ours = &r.Segments[i]
					}
				}
				theirs := k.pick(kind)
				if !k.analysed[kind] && theirs == nil {
					continue // the key never looked: nothing to judge
				}
				signal, source := "none", "none"
				if ours != nil {
					signal = string(ours.Signal)
				}
				if theirs != nil {
					source = "source " + theirs.source
				}
				ts := []*tally{
					byLabel.get(label + " " + string(kind)),
					bySignal.get(string(kind) + " ours:" + signal),
					bySource.get(string(kind) + " theirs:" + source),
					byKind.get(group + " " + string(kind)),
				}
				problem := ""
				for _, t := range ts {
					switch {
					case ours == nil && theirs == nil:
					case ours == nil:
						t.missed++
						problem = "missed"
					case theirs == nil:
						t.extra++
						problem = "extra"
						for _, o := range k.others {
							if overlaps(ours.StartMs, ours.EndMs, o.start, o.end) {
								problem = "extra (the key has a " + string(o.kind) + " there)"
							}
						}
					case !overlaps(ours.StartMs, ours.EndMs, theirs.start, theirs.end):
						t.wrong++
						problem = "elsewhere"
					default:
						t.found++
						ds, de := ours.StartMs-theirs.start, ours.EndMs-theirs.end
						t.dStart = append(t.dStart, ds)
						t.dEnd = append(t.dEnd, de)
						if max(ds, -ds) > 3000 || max(de, -de) > 3000 {
							problem = fmt.Sprintf("boundaries %+.1fs %+.1fs", float64(ds)/1000, float64(de)/1000)
						}
					}
				}
				if problem != "" {
					fmt.Fprintf(dis, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", label, rel, kind, problem,
						span(ours != nil, func() (int64, int64) { return ours.StartMs, ours.EndMs }),
						span(theirs != nil, func() (int64, int64) { return theirs.start, theirs.end }),
						signal, source)
				}
			}
		}
	}
	byKind.print(os.Stdout, "By kind of title")
	bySignal.print(os.Stdout, "By our signal")
	bySource.print(os.Stdout, "By the key's source")
	byLabel.print(os.Stdout, "By sample entry")
}

// episodes lists a season folder's videos the key looked at, at most n.
func episodes(dir, root string, key map[string]*keyFile, n int) []string {
	all, err := reelmark.Videos([]string{dir})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return nil
	}
	var out []string
	for _, p := range all {
		rel, _ := filepath.Rel(root, p)
		if k := key[rel]; k != nil && (k.analysed[reelmark.Intro] || k.analysed[reelmark.Outro] || len(k.segments) > 0) {
			out = append(out, p)
		}
		if len(out) == n {
			break
		}
	}
	return out
}

func span(ok bool, f func() (int64, int64)) string {
	if !ok {
		return "-"
	}
	s, e := f()
	return reelmark.Clock(s) + "-" + reelmark.Clock(e)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "reelmark-eval:", err)
	os.Exit(1)
}
