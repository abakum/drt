package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/abakum/go-taglib"
)

func TestTitleFromFilename(t *testing.T) {
	for _, name := range []string{"03 Thrill", "03 Thrill.mp4", "03 Thrill.ac3.mp4", "03 Thrill.AC3.MP4"} {
		t.Run(name, func(t *testing.T) {
			_, album, _, title := oaet(filepath.Join("Album.v2", name))
			tags := newTags()
			tags.parse(album, title)
			if title != "03 Thrill" || !slices.Equal(tags[taglib.Title], []string{"Thrill"}) ||
				!slices.Equal(tags[taglib.TrackNumber], []string{"03"}) {
				t.Fatalf("title %q, tags %v", title, tags)
			}
		})
	}
	const title = "04 Lost My Soul (I'm So Damn Tired..)"
	_, album, _, got := oaet(filepath.Join("Album.v2", title+".ac3.mp4"))
	tags := newTags()
	tags.parse(album, got)
	if got != title || !slices.Equal(tags[taglib.Title], []string{strings.TrimPrefix(title, "04 ")}) ||
		len(tags[taglib.Composer]) != 0 || len(tags[taglib.Subtitle]) != 0 {
		t.Fatalf("title %q, tags %v", got, tags)
	}
	for _, composer := range []string{"", "Сергей Прокофьев"} {
		name := strings.TrimSpace("04 " + composer) + " - Соната (Allegro..)"
		tags := newTags()
		tags.parse(album, name)
		if strings.Join(tags[taglib.Composer], "") != composer ||
			!slices.Equal(tags[taglib.Subtitle], []string{"Allegro.."}) ||
			!slices.Equal(tags[taglib.TrackNumber], []string{"04"}) {
			t.Fatalf("%q: unexpected tags %v", name, tags)
		}
	}
}

func TestParseValsDelimiters(t *testing.T) {
	if got := parseVals("Track (unfinished", "(", ")"); len(got) != 0 {
		t.Fatalf("unclosed subtitle: %q", got)
	}
	if got := parseVals("Track «» «first»«second» «unfinished", "«", "»"); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("quoted subtitles: %q", got)
	}
}

func TestClearedComposerStaysCleared(t *testing.T) {
	ff := ffCoverFixture(t)
	file := filepath.Join(t.TempDir(), "04 Lost My Soul.mp4")
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "sine=d=0.2", "-c:a", "aac", file).CombinedOutput(); err != nil {
		t.Fatalf("MP4 fixture: %v: %s", err, output)
	}
	t.Cleanup(func() { sources.Delete(file) })
	att := &ATT{album: "Album", title: "04 Lost - My Soul"}
	swrpp(file, att, nil, true)
	if !slices.Equal(att.tags[taglib.Composer], []string{"Lost"}) {
		t.Fatalf("expected inferred composer before editing: %v", att.tags)
	}
	swrpp(file, att, newTags("Title=Lost My Soul", "Composer="), true)
	swrpp(file, att, newTags("Comment=Another edit"), true)
	actual := readTags(file)
	if _, exists := actual[taglib.Composer]; exists || !slices.Equal(actual[taglib.Title], []string{"Lost My Soul"}) {
		t.Fatalf("unexpected saved tags: %v", actual)
	}
}

func TestPCMVideoExport(t *testing.T) {
	ff := ffCoverFixture(t)
	dir := t.TempDir()
	source := filepath.Join(dir, "pcm.mov")
	if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i", "color=s=32x32:d=0.2",
		"-f", "lavfi", "-i", "sine=d=0.2", "-c:v", "mpeg4", "-c:a", "pcm_s24le", source).CombinedOutput(); err != nil {
		t.Fatalf("PCM video fixture: %v: %s", err, output)
	}
	for _, ext := range []string{dotMOV, dotMP4, dotFLAC, dotMP3} {
		t.Cleanup(func() { sources.Delete(filepath.Join(dir, "pcm"+ext)) })
	}
	audio, probes, _ := probe(dir, filepath.Base(source), false)
	tags := newTags()
	outputs := tags.timeLine("album", dir, source, audio, "", false, probes...)
	if len(outputs) != 3 {
		t.Fatalf("expected MP4, FLAC and MP3, got %v", outputs)
	}
	for _, output := range outputs {
		if _, err := os.Stat(output); err != nil {
			t.Fatal(err)
		}
	}
	info, err := coverProbe(outputs[0])
	if err != nil || len(info.Streams) != 2 || info.Streams[0].Codec != "mpeg4" || info.Streams[1].Codec != "flac" {
		t.Fatalf("expected MPEG-4 video and FLAC audio, got %+v: %v", info, err)
	}
	for _, stream := range []struct{ spec, codec string }{{"v:0", "copy"}, {"a:0", "pcm_s24le"}} {
		hash := func(path string) string {
			t.Helper()
			data, err := exec.Command(ff, "-v", "error", "-i", path, "-map", "0:"+stream.spec, "-c", stream.codec, "-f", "hash", "-").CombinedOutput()
			if err != nil {
				t.Fatalf("hash of %s in %s: %v: %s", stream.spec, path, err, data)
			}
			return string(data)
		}
		if hash(source) != hash(outputs[0]) {
			t.Errorf("stream %s changed", stream.spec)
		}
	}
}

func TestAC3Export(t *testing.T) {
	ff := ffCoverFixture(t)
	for _, mode := range []string{"native", "wasm"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "audio.ac3")
			if output, err := exec.Command(ff, "-v", "error", "-f", "lavfi", "-i",
				"aevalsrc=0.1*sin(2*PI*440*t)|0.2*sin(2*PI*660*t)|0.1*sin(2*PI*880*t)|0|0|0:s=48000:d=0.3:c=5.1",
				"-c:a", "ac3", file).CombinedOutput(); err != nil {
				t.Fatalf("AC3 fixture: %v: %s", err, output)
			}
			if mode == "wasm" {
				t.Setenv("PATH", t.TempDir())
				t.Setenv("XDG_CACHE_HOME", t.TempDir())
			}
			mp4, mp3 := filepath.Join(dir, "audio.mp4"), filepath.Join(dir, "audio.mp3")
			t.Cleanup(func() {
				for _, path := range []string{file, mp4, mp3} {
					sources.Delete(path)
				}
			})
			tags := newTags("Title=AC3 export")
			tags.timeLine("album", dir, file, "ac3", "", true, "format_name=ac3")
			for _, path := range []string{mp4, mp3} {
				info, err := coverProbe(path)
				if err != nil || mediaTag(info.Format.Tags, "title") != "AC3 export" {
					t.Fatalf("export tags in %s: %+v, %v", path, info, err)
				}
			}
			original, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			copied, err := exec.Command(ff, "-v", "error", "-i", mp4, "-map", "0:a:0", "-c:a", "copy", "-f", "ac3", "-").Output()
			if err != nil || string(copied) != string(original) {
				t.Fatalf("export changed AC3 packets: %v", err)
			}
			probe, err := exec.LookPath(filepath.Join(filepath.Dir(ff), ffprobe))
			if err != nil {
				t.Fatal(err)
			}
			channels, err := exec.Command(probe, "-v", "error", "-select_streams", "a:0", "-show_entries", "stream=channels", "-of", "csv=p=0", mp3).Output()
			if err != nil || strings.TrimSpace(string(channels)) != "2" {
				t.Fatalf("expected stereo MP3, got %q: %v", channels, err)
			}
			filter, ok := mp3Filter(dir, []string{"-i", "./audio.mp3"}, false)
			_, gain, _ := strings.Cut(filter, "volume=")
			db, err := strconv.ParseFloat(strings.TrimSuffix(gain, "dB"), 64)
			if !ok || err != nil || db < -0.7 || db > 0.7 {
				t.Fatalf("decoded MP3 peak not near -1 dBFS: %q", filter)
			}
		})
	}
}

func TestFFFallbackLink(t *testing.T) {
	binExt, linkExt := "", ".custom"
	if runtime.GOOS == "windows" {
		binExt, linkExt = ".exe", ".exe"
		t.Setenv("PATHEXT", ".COM;.EXE")
		t.Setenv("NoDefaultCurrentDirectoryInExePath", "1")
	}
	linkDir := t.TempDir()
	for _, tc := range []struct {
		name            string
		ffmpeg, ffprobe bool
	}{
		{"both", true, true},
		{"ffmpeg only", true, false},
		{"ffprobe only", false, true},
		{"neither", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binDir := t.TempDir()
			t.Setenv("PATH", binDir)
			for _, tool := range []struct {
				name    string
				present bool
			}{{ffmpeg, tc.ffmpeg}, {ffprobe, tc.ffprobe}} {
				want := filepath.Join(linkDir, tool.name+linkExt)
				if tool.present {
					if err := os.WriteFile(filepath.Join(binDir, tool.name+binExt), nil, 0755); err != nil {
						t.Fatal(err)
					}
					want = ""
				}
				if got := ffFallbackLink(tool.name, linkDir, linkExt); got != want {
					t.Errorf("ffFallbackLink(%q) = %q, want %q", tool.name, got, want)
				}
			}
		})
	}
}

func TestFFFallbackLinkRelativePATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("relative PATH test uses Unix executable names and permissions")
	}
	binDir := t.TempDir()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(wd, binDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", rel)
	t.Setenv("GODEBUG", "execerrdot=1")
	for _, bin := range []string{ffmpeg, ffprobe} {
		if err := os.WriteFile(filepath.Join(binDir, bin), nil, 0755); err != nil {
			t.Fatal(err)
		}
		if _, err := exec.LookPath(bin); !errors.Is(err, exec.ErrDot) {
			t.Fatalf("LookPath(%q) error = %v, want ErrDot", bin, err)
		}
		if got := ffFallbackLink(bin, binDir, ""); got != "" {
			t.Errorf("ffFallbackLink(%q) = %q, want no link", bin, got)
		}
	}
}
