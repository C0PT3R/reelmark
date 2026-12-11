# reelmark

reelmark finds the **intros**, **recaps** and **end credits** of video
files, series and films, and gives them as MSFP segments: a kind (`intro`,
`recap` or `outro`) with a start and an end in milliseconds.

```json
{"path":"Season 1/S01E02.mkv","segments":[{"kind":"intro","startMs":64320,"endMs":154290,"signal":"chromaprint"},{"kind":"outro","startMs":1402110,"endMs":1440000,"signal":"chapter"}]}
```

## How it finds them

1. **Named chapters.** A chapter called `Opening`, `Intro`, `Ending`,
   `Credits`, `End Credits`, `Générique`, `Générique de fin`, `Vorspann`,
   `Abspann`… is taken as it is. The table of names (`chapters.go`) is
   small, open and multilingual; titles are compared lower-case, without
   accents and numbering (`02. End Credits`, `OP 2`). Recap chapters
   (`Previously On`, `Was bisher geschah`…) count from the start of the
   file, logos included. A film's chapter called `Ending` is the end of
   its story, not credits. An episode's last chapter left unnamed (no
   title, a timecode, a bare number, `Chapter 4`), 10 s to 2 min long,
   in the second half and running to the end, is its credits, when
   neither a named chapter nor shared music found them.
2. **Audio shared by the episodes of a season.** The first ten and last
   eight minutes of each episode's audio are fingerprinted with
   Chromaprint (ffmpeg's `chromaprint` muxer, raw frames, one every
   124 ms). Every pair of episodes is compared at every shift: frames
   match when at most 6 of their 32 bits differ, and the longest stretch
   of matches (a few seconds of mismatch allowed inside it) is what the
   two share. Silence and held notes are left out (they match anything
   quiet). Each pair votes for the stretch on both sides; votes within a
   few seconds of each other add up, and the stretch most others share
   wins, if its length is plausible (intros 10 s to 3 min, credits 10 s to
   15 min, ending at most 3 min before the end: music shared further back
   is a cue the story repeats). A short stretch shared at the very start
   (under 20 s, starting in the first 2 s) is a sting or a logo every
   episode opens with, not an intro. An opening most episodes share before
   their titles, from their very start (a narrated prologue, a series'
   spoken introduction), is a second intro.
3. **Dark frames at the end**, for credits: the key frames of the last
   minutes are decoded small and grey, and a run of mostly black ones
   (at least 20 s, reaching the end) is taken as credits on black.
   Frames of a crawl dense with names, less dark, carry the run on but
   don't start it. They are decoded only when chapters and shared music
   found no credits, and not at all when the caller measured them
   already (`KeyFrameFilter`, given back through `Analyser.Dark`; a
   media server making seek-bar previews decodes the key frames anyway).
   Silences are measured too. Films, which have no other episodes, rely
   on chapters and dark frames.
4. **Names rolling up at the end**, for an episode's credits none of the
   above found (names rolling up a light background beside a picture, over
   music that changes from episode to episode): its last minute is decoded
   at 4 pictures a second, 160 x 720 grey (narrow and tall: a slow roll
   moves less than a line of a small picture), and each picture is
   compared with the one before, in four upright strips. A strip that
   matches the picture before moved up by 3 to 64 lines much better than
   unmoved is rolling; a roll of at least 8 s, ending within 6 s of the
   end, is taken as credits.
5. **Recaps by picture**, when the caller has pictures of the season's
   episodes (a media server's seek-bar previews, one every few seconds):
   the first three minutes of an episode are decoded at 4 pictures a
   second, shrunk to 9 x 8 grey and hashed, and compared with the pictures
   of up to five earlier episodes. A recap is a run of pictures seen
   before, from near the start, carried on to the black that ends it.
   Pictures seen at about the same time in earlier episodes' starts are
   an opening every episode repeats (a prologue, a narration, logos), and
   a generic picture that matches moments far apart counts for nothing.
   Recap chapters (`Previously On`…) win over pictures.
6. **The credits' start, refined.** Whatever found the credits, their
   start is checked on the frames around it (from 90 s before to 30 s
   after, decoded at 4 frames a second): it moves back to the black
   after the story's last shot, through any names on black, names beside
   a clip (up to 40 s) and a series' logo of a few seconds, and lands in
   the middle of that black. That black is at most 10 s before where the
   credits were found: credits that start on a picture have none, and a
   dark moment of the story further back isn't theirs. With no black
   near, credits music that began under the story's last scene leads to
   the first black up to 30 s later that names on black follow. Credits
   found by shared music that end less than 40 s from the end run to it
   (studio logos).

What is read of a file is cached by its **fingerprint** (its size and a
hash of three 256 KiB pieces), so a second run reads only those pieces.
Pictures (an episode's start, the frames around a credits start) are
decoded and cached in 30 s blocks, so a stretch that moved between runs
decodes only the blocks it didn't have.
Files are read one at a time, audio decoded at 11 kHz mono and video at
key frames only, to keep the load low.

## Use

```sh
go install github.com/C0PT3R/reelmark/cmd/reelmark@latest
reelmark -cache ~/.cache/reelmark "Show/Season 1"   # a season: its episodes compared
reelmark -film -cache ~/.cache/reelmark film.mkv    # films, one by one
```

It needs `ffmpeg` and `ffprobe` with Chromaprint (`ffmpeg -muxers | grep
chromaprint`).

The small pictures reelmark decodes (an episode's start, the credits'
start) can be decoded on an NVIDIA GPU (`Tools{GPU: "cuda"}`): four to
eight times faster, and the processor stays free. If the GPU fails, the
processor decodes.

As a package:

```go
a := reelmark.Analyser{Reader: reelmark.Reader{CacheDir: dir}}
for _, r := range a.AnalyseSeason(ctx, episodes) {
	fmt.Println(r.Path, r.Segments, r.Err)
}
film := a.AnalyseFilm(ctx, path)
```

`r.Err` says why a file couldn't be read, or which later step failed (the
dark frames, the credits roll, the credits' start, a recap's pictures):
its segments are then not a finished marking.

Files are read with ffmpeg's file protocol only. A program reading files
others can write should give each file's type, from its own sniff of the
file (`Tools{Demuxer: ...}`, ffmpeg's demuxer name; "" refuses the file):
otherwise ffmpeg guesses, and a "video" that is really a playlist or a
concat list makes it read other files. `Tools{Nice: 19}` runs ffmpeg and
ffprobe at the lowest priority.

`reelmark.DetectionVersion` changes when what reelmark finds of the same
files changes (a signal added, a threshold moved): a caller that keeps
its marks marks its files again when it differs from the one they were
made with.

`cmd/reelmark-eval` measures the results, and other detectors' results,
against a key checked by eye on a small working sample (right within 3 s
and 1 s, found, missed, extra, boundary differences); see its doc comment.

## How it's made

reelmark's maintainer defines its product vision, architecture, security model and engineering rules, and retains authority over design decisions. Claude (Anthropic's AI) writes most of the code within those rules. Claude's commits carry a `Co-Authored-By: Claude` trailer. The code is checked by its unit tests and the evaluator above. It hasn't had an independent security review yet.

## License

Copyright © 2026 C0PT3R. Licensed under the [GNU Affero General Public License, version 3](LICENSE) only (AGPL-3.0-only).
