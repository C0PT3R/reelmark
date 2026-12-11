package reelmark

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// clip makes a video of seconds with sound; skipped without ffmpeg.
func clip(t *testing.T, path, seconds string) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	gen := exec.Command("ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=s=320x180:r=10", "-f", "lavfi", "-i", "sine=f=440:r=44100",
		"-t", seconds, "-g", "20", "-c:v", "libx264", "-c:a", "aac", path)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("making a clip: %v: %s", err, out)
	}
}

// With the caller's demuxer, a "video" that is really a concat list is
// read as that type, and fails: it never reaches the file it names. A
// file the caller gives no demuxer for isn't read.
func TestDemuxerForced(t *testing.T) {
	dir := t.TempDir()
	clip(t, filepath.Join(dir, "clip.mkv"), "5")
	list := filepath.Join(dir, "list.mkv")
	if err := os.WriteFile(list, []byte("ffconcat version 1.0\nfile 'clip.mkv'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	guessed := Tools{}
	if p, err := guessed.ReadProbe(ctx, list); err != nil || !p.HasVideo {
		t.Skipf("ffmpeg here doesn't follow the list when guessing (%v %v): nothing to show", p, err)
	}
	forced := Tools{Demuxer: func(string) string { return "matroska" }, Nice: 19}
	if p, err := forced.ReadProbe(ctx, list); err == nil {
		t.Errorf("a concat list read as Matroska: %+v", p)
	}
	if _, _, err := forced.pictures(ctx, list, 0, 1_000, 1, 32, 18); err == nil {
		t.Error("a concat list's pictures read")
	}
	if p, err := forced.ReadProbe(ctx, filepath.Join(dir, "clip.mkv")); err != nil || p.DurationMs < 4_000 {
		t.Errorf("the clip itself: %+v %v", p, err)
	}
	none := Tools{Demuxer: func(string) string { return "" }}
	if _, err := none.ReadProbe(ctx, list); !errors.Is(err, errNoDemuxer) {
		t.Errorf("no demuxer given: %v", err)
	}
}

// A later step that fails (here the dark frames' read) is said in the
// result's Err: the marking isn't taken for finished.
func TestLaterStepFailureSaid(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("no ffmpeg")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "film.mkv")
	clip(t, path, "60")
	// An ffmpeg that fails the dark frames' read alone (video only).
	wrapper := filepath.Join(dir, "ffmpeg")
	script := "#!/bin/sh\ncase \"$*\" in *aresample*) exec " + ff + " \"$@\";; *blackframe*) exit 1;; esac\nexec " + ff + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	a := Analyser{Reader: Reader{Tools: Tools{FFmpeg: wrapper}}}
	r := a.AnalyseFilm(context.Background(), path)
	if r.Err == nil || r.Media == nil {
		t.Errorf("a failed dark frames' read: %+v", r)
	}
	a.Reader.Tools.FFmpeg = ff
	if r := a.AnalyseFilm(context.Background(), path); r.Err != nil {
		t.Errorf("with ffmpeg whole: %v", r.Err)
	}
}
