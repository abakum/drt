package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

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
