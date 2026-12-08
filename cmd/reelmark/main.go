// Command reelmark prints the intros, recaps and credits of video files as JSON,
// one line per file.
//
// Usage:
//
//	reelmark [-cache dir] season-folder-or-episodes...
//	reelmark -film [-cache dir] film...
//
// Without -film, the files given (or the videos in the folders given) are
// the episodes of one season, compared with each other.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/C0PT3R/reelmark"
)

func main() {
	film := flag.Bool("film", false, "each file is a film")
	cache := flag.String("cache", "", "cache folder (none if empty)")
	ffmpeg := flag.String("ffmpeg", "ffmpeg", "ffmpeg program")
	ffprobe := flag.String("ffprobe", "ffprobe", "ffprobe program")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: reelmark [-film] [-cache dir] files or folders...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	// Ctrl-C cancels the context, which stops the running ffmpeg.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	paths, err := reelmark.Videos(flag.Args())
	if err != nil {
		fmt.Fprintln(os.Stderr, "reelmark:", err)
		os.Exit(1)
	}
	a := reelmark.Analyser{
		Reader: reelmark.Reader{
			Tools:    reelmark.Tools{FFmpeg: *ffmpeg, FFprobe: *ffprobe},
			CacheDir: *cache,
		},
		Progress: func(path string, err error) {
			if err != nil {
				fmt.Fprintln(os.Stderr, "reelmark:", err)
			}
		},
	}
	var results []reelmark.Result
	if *film {
		for _, p := range paths {
			results = append(results, a.AnalyseFilm(ctx, p))
		}
	} else {
		results = a.AnalyseSeason(ctx, paths)
	}
	enc := json.NewEncoder(os.Stdout)
	failed := false
	for _, r := range results {
		if r.Err != nil {
			failed = true
			continue
		}
		enc.Encode(r)
	}
	if failed {
		os.Exit(1)
	}
}
