package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/abakum/go-taglib"
)

func TestCoverTag(t *testing.T) {
	const path = `../images/front = 1, stage.png`
	for _, args := range [][]string{{`"Cover=` + path + `"`, "=="}, {"==", `"coVER=` + path + `"`}} {
		tags := newTags(args...)
		if _, ok := tags["=="]; !ok || coverValue(tags) != path {
			t.Fatalf("newTags(%q) = %#v", args, tags)
		}
	}
	for _, path := range []string{`C:\Images\The Show\cover.png`, `/tmp/front=1.png`, path, ""} {
		for _, arg := range []string{"cover=" + path, `cover="` + path + `"`} {
			if got := coverValue(newTags("Cover=first.png", arg)); got != path {
				t.Errorf("%q: Cover = %q, want %q", arg, got, path)
			}
		}
	}
}

func coverFixture(t *testing.T, path string, shade uint8) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	img.Set(0, 0, color.RGBA{R: shade, A: 255})
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
}

func ffCoverFixture(t *testing.T) string {
	t.Helper()
	var ff string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		path, err := exec.LookPath(filepath.Join(dir, ffmpeg))
		if err != nil || !filepath.IsAbs(path) {
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil && !strings.EqualFold(trimExt(filepath.Base(resolved)), drt) {
			if _, err := exec.LookPath(filepath.Join(dir, ffprobe)); err == nil {
				t.Setenv("PATH", dir)
				ff = path
				break
			}
		}
	}
	if ff == "" {
		t.Skip("native FFmpeg and ffprobe not found in PATH")
	}
	old := ctx
	ctx = context.Background()
	t.Cleanup(func() { ctx = old })
	return ff
}

func setCoverTime(t *testing.T, path string, stamp time.Time) {
	t.Helper()
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

func TestSelectCover(t *testing.T) {
	ffCoverFixture(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "foo.bar")
	if err := os.WriteFile(file, []byte("media"), 0644); err != nil {
		t.Fatal(err)
	}
	full, stem, shared := file+".png", filepath.Join(dir, "foo.PNG"), filepath.Join(dir, "cover.png")
	explicit := filepath.Join(t.TempDir(), "front = 1, stage.png")
	for _, path := range []string{full, stem, shared, explicit} {
		coverFixture(t, path, 1)
	}
	check := func(given string, converting bool, want string) {
		t.Helper()
		if got, ok := selectCover(file, given, converting, false); got.path != want || ok != (want != "") || (ok && len(got.png) == 0) {
			t.Errorf("selectCover(%q, %t) = %q, %t, want %q", given, converting, got.path, ok, want)
		}
	}
	check(explicit, true, explicit)
	check("missing.png", false, "")
	check("", false, full)
	setCoverTime(t, full, time.Unix(10000, 0))
	check("", true, stem)
	check(filepath.Base(full), true, full)
	setCoverTime(t, full, time.Now().Add(time.Hour))
	check("", true, full)
	for _, path := range []string{full, stem} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "foo.bar.csv"), []byte("title,artist\n"), 0644); err != nil {
		t.Fatal(err)
	}
	check("", true, shared)
}

func TestWriteMP3SemicolonLists(t *testing.T) {
	ff := ffCoverFixture(t)
	file := filepath.Join(t.TempDir(), "track.mp3")
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=d=0.2", file).CombinedOutput(); err != nil {
		t.Skipf("fixture: %v: %s", err, output)
	}
	if err := taglib.WriteTags(file, map[string][]string{
		"GROUPING": {"Sonata; Piano"}, "CONDUCTOR": {"First;Second"},
		"INVOLVEDPEOPLE": {"School;College"}, "TITLE": {"One; Two"},
		"ARTIST": {"Soloist; Pianist"}, "CUSTOMLIST": {"First value;Second value"},
		HT: {"#SonataPiano #FirstSecond #SchoolCollege"},
	}, 0); err != nil {
		t.Fatal(err)
	}
	tags := readTags(file)
	for key, want := range map[string]string{
		"GROUPING": "Sonata|Piano", "CONDUCTOR": "First|Second", "INVOLVEDPEOPLE": "School|College", "TITLE": "One; Two",
		"ARTIST": "Soloist|Pianist", "CUSTOMLIST": "First value|Second value",
		HT: "#SonataPiano #FirstSecond #SchoolCollege",
	} {
		if got := strings.Join(tags[key], "|"); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	stored, err := taglib.ReadTags(file)
	if err != nil || strings.Join(stored["GROUPING"], "|") != "Sonata; Piano" {
		t.Fatalf("reading rewrote GROUPING: %q, %v", stored["GROUPING"], err)
	}
	// Test the writer with unnormalized metadata, not just the read path.
	toWrite := Tags(stored)
	toWrite.fixKey()
	toWrite.write(file)
	stored, err = taglib.ReadTags(file)
	want := "#College #First #First_value #One_Two #Pianist #Piano #School #Second #Second_value #Soloist #Sonata"
	if got := strings.Join(stored[HT], "|"); err != nil || got != want {
		t.Fatalf("stored HASHTAGS = %q, want %q: %v", got, want, err)
	}
}

func TestFLACExportMP3Hashtags(t *testing.T) {
	ff := ffCoverFixture(t)
	dir := t.TempDir()
	flac := filepath.Join(dir, "track.flac")
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=d=0.2", flac).CombinedOutput(); err != nil {
		t.Fatalf("FLAC fixture: %v: %s", err, output)
	}
	fields := Tags{
		"CONDUCTOR":      {"First", "Second"},
		"GROUPING":       {"Sonata", "Piano"},
		"INVOLVEDPEOPLE": {"School", "College"},
	}
	if err := taglib.WriteTags(flac, fields, 0); err != nil {
		t.Fatal(err)
	}
	input := readTags(flac)
	for key, want := range fields {
		if !slices.Equal(input[key], want) {
			t.Fatalf("FLAC %s = %q, want %q", key, input[key], want)
		}
	}
	outs := input.timeLine("Album", dir, flac, "flac", "", false, "format_name=flac")
	mp3 := filepath.Join(dir, "track.mp3")
	defer sources.Delete(flac)
	defer sources.Delete(mp3)
	if !slices.Equal(outs, []string{mp3}) {
		t.Fatalf("exported %q, want %q", outs, mp3)
	}
	check := func() {
		t.Helper()
		stored, err := taglib.ReadTags(mp3)
		if err != nil {
			t.Fatal(err)
		}
		want := "#Album #College #First #Piano #School #Second #Sonata #track"
		if got := strings.Join(stored[HT], "|"); got != want {
			t.Errorf("stored MP3 HASHTAGS = %q, want %q", got, want)
		}
	}
	check()
	pic := filepath.Join(dir, "cover.png")
	coverFixture(t, pic, 1)
	image, ok := selectCover(mp3, "", true, true)
	if !ok || !writeCover(mp3, image) {
		t.Fatal("could not add cover to the exported MP3")
	}
	check()
}

func TestWriteCoverFormats(t *testing.T) {
	ff := ffCoverFixture(t)
	for _, tc := range []struct {
		ext, codec string
		supported  bool
	}{
		{"mp3", "libmp3lame", true}, {"flac", "flac", true}, {"m4a", "aac", true},
		{"aiff", "pcm_s16be", true}, {"mka", "flac", true}, {"ogg", "libvorbis", true},
		{"wav", "pcm_s16le", false}, {"wma", "wmav2", false},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "foo."+tc.ext)
			pic := filepath.Join(t.TempDir(), "cover.png")
			coverFixture(t, pic, 2)
			if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=d=0.2",
				"-c:a", tc.codec, "-metadata", "title=Test cover", file).CombinedOutput(); err != nil {
				t.Skipf("fixture: %v: %s", err, output)
			}
			if tc.ext == "mp3" {
				for _, key := range []string{"ARTIST", "CONDUCTOR", "GROUPING", "INVOLVEDPEOPLE"} {
					if err := taglib.WriteTags(file, map[string][]string{key: {"First", "Second"}}, 0); err != nil {
						t.Fatal(err)
					}
				}
				tags := readTags(file)
				for _, key := range []string{"ARTIST", "CONDUCTOR", "GROUPING", "INVOLVEDPEOPLE"} {
					if len(tags[key]) != 2 {
						t.Fatalf("fixture lost list %s: %q", key, tags[key])
					}
				}
			}
			stamp := time.Unix(10000, 0)
			setCoverTime(t, file, stamp)
			setCoverTime(t, pic, stamp)
			original, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			if got := mediaHasNoCover(file); got != tc.supported {
				t.Fatalf("Show Cover= for %s: got %t, want %t", tc.ext, got, tc.supported)
			}
			image := readCoverImage(pic, true)
			ok := writeCover(file, image)
			if !ok && tc.supported {
				t.Fatal("native cover was not written")
			}
			if ok && tc.ext == "wav" {
				t.Fatal("unexpected native WAV cover")
			}
			info, err := os.Stat(file)
			if err != nil || !info.ModTime().Equal(stamp) || info.Mode().Perm() != original.Mode().Perm() {
				t.Fatalf("file timestamps or permissions changed: %v, %v", info, err)
			}
			picture, err := os.Stat(pic)
			if err != nil || !picture.ModTime().Equal(stamp) {
				t.Fatalf("picture timestamp changed: %v, %v", picture, err)
			}
			if ok {
				if mediaHasNoCover(file) {
					t.Fatal("embedded cover reported as absent")
				}
				if !writeCover(file, image) {
					t.Fatal("repeating the same cover failed")
				}
				repeat, err := os.Stat(file)
				if err != nil || !os.SameFile(info, repeat) {
					t.Fatal("same cover rewrote the file")
				}
				coverFixture(t, pic, 5)
				if !writeCover(file, readCoverImage(pic, true)) {
					t.Fatal("could not replace an existing cover")
				}
				after, err := coverProbe(file)
				if err != nil || len(after.Streams) != 2 {
					t.Fatalf("replacement left extra streams: %+v, %v", after.Streams, err)
				}
				if tc.ext == "wma" {
					return
				}
				fallback := filepath.Join(dir, "cover.png")
				coverFixture(t, fallback, 6)
				if got, ok := applyCover(file, "", true, false, false); !ok || got.path != fallback {
					t.Fatalf("Cover= did not select fallback: %q, %t", got.path, ok)
				}
				if err := os.Remove(fallback); err != nil {
					t.Fatal(err)
				}
				applyCover(file, "", true, true, true)
				after, err = coverProbe(file)
				if err != nil || len(after.Streams) != 1 || after.Streams[0].Type != "audio" {
					t.Fatalf("Cover= did not remove the image: %+v, %v", after.Streams, err)
				}
				if !mediaHasNoCover(file) {
					t.Fatal("missing cover was not detected")
				}
				if _, err := os.Stat(file + ".png"); !os.IsNotExist(err) {
					t.Fatalf("Cover= unexpectedly generated a spectrogram: %v", err)
				}
				info, err = os.Stat(file)
				if err != nil || !info.ModTime().Equal(stamp) {
					t.Fatalf("cover removal changed file date: %v, %v", info, err)
				}
			} else if !os.SameFile(original, info) {
				t.Fatal("failed native cover replaced the original")
			}
		})
	}
}

func TestCoverWithWASM(t *testing.T) {
	ff := ffCoverFixture(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	file := filepath.Join(dir, "foo.flac")
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=d=0.2", file).CombinedOutput(); err != nil {
		t.Fatalf("fixture: %v: %s", err, output)
	}
	pic := filepath.Join(t.TempDir(), "cover.png")
	coverFixture(t, pic, 3)
	got, ok := selectCover(file, pic, false, false)
	if !ok || got.path != pic {
		t.Fatalf("WASM image selection = %q, %t", got.path, ok)
	}
	if err := os.Remove(pic); err != nil {
		t.Fatal(err)
	}
	if !writeCover(file, got) {
		t.Fatal("WASM cover write did not reuse the decoded image")
	}
}

func TestCoverPreservesMatroska(t *testing.T) {
	ff := ffCoverFixture(t)
	dir := t.TempDir()
	file, pic, meta := filepath.Join(dir, "foo.mkv"), filepath.Join(dir, "cover.png"), filepath.Join(dir, "chapters.ffmeta")
	coverFixture(t, pic, 4)
	if err := os.WriteFile(meta, []byte(";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=200\ntitle=Chapter One\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "color=s=32x32:d=0.2", "-f", "lavfi",
		"-i", "sine=d=0.2", "-i", meta, "-map", "0:v", "-map", "1:a", "-map", "1:a", "-map_chapters", "2",
		"-metadata:s:a:1", "language=deu", "-c:v", "ffv1", "-c:a", "flac", file).CombinedOutput(); err != nil {
		t.Skipf("fixture: %v: %s", err, output)
	}
	before, err := coverProbe(file)
	if err != nil {
		t.Fatal(err)
	}
	if !writeCover(file, readCoverImage(pic, true)) {
		t.Fatal("native Matroska cover failed")
	}
	after, err := coverProbe(file)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := nativeCover(after, true)
	if err != nil || idx < 0 || !preservedMedia(before, after, -1, idx) || len(after.Chapters) != 1 || len(after.Streams) != 4 {
		t.Fatalf("lost streams or chapters: %+v", after)
	}
}

func TestTimecodeMuxError(t *testing.T) {
	streams := []coverStream{{Index: 0, Type: "video"}, {Index: 1, Type: "video"},
		{Index: 2, Type: "data", CodecTag: "tmcd"}, {Index: 3, Type: "data", CodecTag: "other"}}
	const prefix = "[mp4] Could not find tag for codec none in stream #"
	if !timecodeMuxError(prefix+"1, codec not currently supported in container", streams, 1) ||
		timecodeMuxError(prefix+"2, codec not currently supported in container", streams, 1) ||
		timecodeMuxError("Could not write header: Permission denied", streams, 1) {
		t.Fatal("only a mux error identifying the mapped tmcd stream permits retry")
	}
}

func TestCoverMP4TimecodeRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test uses a shell shim for FFmpeg diagnostics")
	}
	ff := ffCoverFixture(t)
	dir := t.TempDir()
	source, pic := filepath.Join(dir, "source.mp4"), filepath.Join(dir, "cover.png")
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "color=s=32x32:r=30:d=0.2",
		"-f", "lavfi", "-i", "sine=d=0.2", "-c:v", "mpeg4", "-c:a", "aac", "-timecode", "00:00:16:16",
		"-metadata", "title=Timecode test", "-metadata:s:v:0", "handler_name=TimeCodeHandler", source).CombinedOutput(); err != nil {
		t.Fatalf("MP4 fixture: %v: %s", err, output)
	}
	if err := taglib.WriteTags(source, map[string][]string{"INVOLVEDPEOPLE": {"First", "Second"}}, 0); err != nil {
		t.Fatal(err)
	}
	before, err := coverProbe(source)
	if err != nil || len(before.Streams) != 3 || !isQuickTimeCode(before.Streams[2]) {
		t.Fatalf("expected a tmcd track, got %+v: %v", before, err)
	}
	coverFixture(t, pic, 1)
	image := readCoverImage(pic, true)
	if err := os.WriteFile(pic, image.png, 0644); err != nil {
		t.Fatal(err)
	}
	shim := `#!/bin/sh
case " $* " in
  *" -map -0:2 "*)
    case "$DRT_TEST_RETRY" in
      fail) exit 1 ;;
      invalid) for last do :; done; cp "$DRT_TEST_SOURCE" "$last"; exit $? ;;
      validation|preserve) exit 99 ;;
    esac
    ;;
  *" -map 0 "*)
    if [ "$DRT_TEST_RETRY" = preserve ]; then
      for last do :; done; cp "$DRT_TEST_PRESERVED" "$last"; exit $?
    fi
    if [ "$DRT_TEST_RETRY" = validation ]; then
      for last do :; done; cp "$DRT_TEST_SOURCE" "$last"; exit $?
    fi
    echo '[mp4] Could not find tag for codec none in stream #2, codec not currently supported in container' >&2
    exit 1 ;;
esac
exec "$DRT_TEST_FFMPEG" "$@"
`
	preserved := filepath.Join(dir, "preserved.mp4")
	if output, err := exec.Command(ff, "-v", "error", "-i", source, "-i", pic, "-map", "0:v:0", "-map", "0:a:0",
		"-map", "1:v:0", "-c", "copy", "-disposition:v:1", "attached_pic", preserved).CombinedOutput(); err != nil {
		t.Fatalf("MP4 fixture with cover and tmcd: %v: %s", err, output)
	}
	textTags, err := taglib.ReadTags(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := taglib.WriteTags(preserved, textTags, 0); err != nil {
		t.Fatal(err)
	}
	withCover, err := coverProbe(preserved)
	idx, _ := nativeCover(withCover, false)
	if err != nil || idx < 0 || !preservedMedia(before, withCover, -1, idx) {
		t.Fatalf("invalid preservation fixture: before tags %v; after tags %v: %v", before.Format.Tags, withCover.Format.Tags, err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, ffmpeg), []byte(shim), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DRT_TEST_FFMPEG", ff)
	t.Setenv("DRT_TEST_SOURCE", source)
	t.Setenv("DRT_TEST_PRESERVED", preserved)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"fail", "invalid", "validation", "success", "preserve"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("DRT_TEST_RETRY", mode)
			file := filepath.Join(t.TempDir(), "target.mp4")
			if err := os.WriteFile(file, data, 0644); err != nil {
				t.Fatal(err)
			}
			wantSuccess := mode == "success" || mode == "preserve"
			if got := writeCover(file, image); got != wantSuccess {
				t.Fatalf("writeCover = %t", got)
			}
			if !wantSuccess {
				if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, data) {
					t.Fatalf("original changed: %v", err)
				}
				return
			}
			after, err := coverProbe(file)
			cover, coverErr := nativeCover(after, false)
			if err != nil || coverErr != nil || cover < 0 || slices.ContainsFunc(after.Streams, isQuickTimeCode) != (mode == "preserve") ||
				(mode == "success" && !slices.Equal(readTags(file)["INVOLVEDPEOPLE"], []string{"First", "Second"})) {
				t.Fatalf("unexpected output: %+v, %v, %v", after, err, coverErr)
			}
			packets := func(path string) []byte {
				t.Helper()
				out, err := exec.Command(ff, "-v", "error", "-i", path, "-map", "0:v:0", "-map", "0:a:0",
					"-c", "copy", "-f", "framehash", "-").CombinedOutput()
				if err != nil {
					t.Fatalf("packet hashes: %v: %s", err, out)
				}
				return out
			}
			if !bytes.Equal(packets(source), packets(file)) {
				t.Fatal("audio or video packets changed")
			}
		})
	}
}

func TestCoverVideoAudio(t *testing.T) {
	ff := ffCoverFixture(t)
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "color=s=32x32:d=0.1", "-c:v", "libx264", "-f", "null", "-").CombinedOutput(); err != nil {
		t.Skipf("libx264: %v: %s", err, output)
	}
	for _, tc := range []struct {
		name, ext, inputCodec, outputCodec, hashCodec string
		wasm                                          bool
	}{
		{"native/flac", ".flac", "flac", "flac", "copy", false},
		{"native/pcm", ".wav", "pcm_s16le", "flac", "pcm_s16le", false},
		{"native/ac3", ".ac3", "ac3", "ac3", "copy", false},
		{"wasm/flac", ".flac", "flac", "flac", "copy", true},
		{"wasm/pcm", ".wav", "pcm_s16le", "flac", "pcm_s16le", true},
		{"wasm/ac3", ".ac3", "ac3", "ac3", "copy", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "foo"+tc.ext)
			if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=d=0.3", "-c:a", tc.inputCodec, file).CombinedOutput(); err != nil {
				t.Fatalf("audio fixture: %v: %s", err, output)
			}
			pic := filepath.Join(dir, "cover.png")
			coverFixture(t, pic, 1)
			if tc.wasm {
				t.Setenv("PATH", t.TempDir())
				t.Setenv("XDG_CACHE_HOME", t.TempDir())
			}
			image, ok := selectCover(file, pic, true, false)
			if !ok {
				t.Fatal("cover selection failed")
			}
			video := file + dotMP4
			spectrumVideo(file, tc.inputCodec, image)
			info, err := coverProbe(video)
			if err != nil {
				t.Fatal(err)
			}
			var audio, visual bool
			for _, stream := range info.Streams {
				audio = audio || (stream.Type == "audio" && stream.Codec == tc.outputCodec)
				visual = visual || (stream.Type == "video" && stream.Disposition["attached_pic"] == 0)
			}
			if !audio || !visual {
				t.Fatalf("expected %s audio and video, got %+v", tc.outputCodec, info.Streams)
			}
			hash := func(path string) []byte {
				t.Helper()
				out, err := exec.Command(ff, "-v", "error", "-i", path, "-map", "0:a:0", "-c:a", tc.hashCodec, "-f", "hash", "-").CombinedOutput()
				if err != nil {
					t.Fatalf("audio hash: %v: %s", err, out)
				}
				return out
			}
			if source, output := hash(file), hash(video); !bytes.Equal(source, output) {
				t.Fatalf("audio hash changed: %s != %s", source, output)
			}
			before, err := os.Stat(video)
			if err != nil {
				t.Fatal(err)
			}
			spectrumVideo(file, tc.inputCodec, image)
			after, err := os.Stat(video)
			if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
				t.Fatal("fresh video was regenerated")
			}
		})
	}
}

func TestCoverVideoFreshness(t *testing.T) {
	ff := ffCoverFixture(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "foo.mp3")
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=d=0.3", file).CombinedOutput(); err != nil {
		t.Skipf("fixture: %v: %s", err, output)
	}
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "color=s=32x32:d=0.1", "-c:v", "libx264", "-f", "null", "-").CombinedOutput(); err != nil {
		t.Skipf("libx264: %v: %s", err, output)
	}
	stamp := time.Unix(10000, 0)
	setCoverTime(t, file, stamp)
	if got, ok := selectCover(file, "", false, true); got.path != "" || ok {
		t.Fatal("spectrogram created without ==")
	}
	generated, ok := selectCover(file, "", true, true)
	if !ok || generated.path != file+".png" || len(generated.png) == 0 {
		t.Fatalf("spectrum fallback = %q, %t", generated.path, ok)
	}
	first, second := file+".png", filepath.Join(t.TempDir(), "older.png")
	coverFixture(t, first, 1)
	coverFixture(t, second, 2)
	setCoverTime(t, second, stamp.Add(-time.Hour))
	video := file + dotMP4
	firstImage := readCoverImage(first, true)
	spectrumVideo(file, "mp3", firstImage)
	before, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	if !writeCover(file, firstImage) {
		t.Fatal("embedding cover failed")
	}
	spectrumVideo(file, "mp3", firstImage)
	repeat, err := os.Stat(video)
	if err != nil || !os.SameFile(before, repeat) || !before.ModTime().Equal(repeat.ModTime()) {
		t.Fatal("embedding or repeating the same cover regenerated the video")
	}
	spectrumVideo(file, "mp3", readCoverImage(second, true))
	info, err := coverProbe(video)
	digest, _ := imageDigest(second)
	if err != nil || mediaTag(info.Format.Tags, "drt_cover_sha256") != digest {
		t.Fatal("selecting an older image did not regenerate the video")
	}
}
