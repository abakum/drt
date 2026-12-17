package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"codeberg.org/gruf/go-ffmpreg/ffmpreg"
	"codeberg.org/gruf/go-ffmpreg/wasm"
	"github.com/tetratelabs/wazero"
)

const (
	ffprobe = "ffprobe"
	ffmpeg  = "ffmpeg"
)

func ffFallbackLink(bin, dir, ext string) string {
	if _, err := exec.LookPath(bin); err == nil || errors.Is(err, exec.ErrDot) {
		return ""
	}
	return filepath.Join(dir, bin+ext)
}

func run(ctx context.Context, writer io.Writer, bin, root string, args ...string) (rc uint32, err error) {
	qArgs := []string{bin}
	for _, arg := range args {
		if strings.Contains(arg, " ") {
			arg = `"` + arg + `"`
		}
		qArgs = append(qArgs, arg)
	}
	out := func(wasm bool) {
		if wasm {
			log.Output(3, "Использую встроенный "+bin+" v5.1.6 wasm")
			// } else {
			// 	log.Output(3, "Надеюсь установлен "+bin+" новей и быстрей чем встроенный v5.1.6 wasm")
		}
		if bin != ffprobe {
			log.Output(3, strings.Join(qArgs, " "))
		}
	}
	if lp, err := exec.LookPath(bin); err == nil {
		// есть ffmpeg
		// C:\Users\user_\go\bin\ffmpeg.exe
		// log.Println(exe, lp, err, "exe, lp, err,")
		if resolved, err := filepath.EvalSymlinks(lp); err == nil && resolved != exe {
			// это внешний ffmpeg
			// log.Println(resolved, err, resolved != exe, "resolved, err, resolved != exe")
			// return 0, nil
			qArgs[0] = lp
			out(false)

			cmd := exec.CommandContext(ctx, lp, args...)
			cmd.Dir = root
			cmd.Stdin = os.Stdin
			cmd.Stdout = writer
			cmd.Stderr = os.Stderr
			err = cmd.Run()
			if cmd.ProcessState == nil {
				return 1, err
			}
			return uint32(cmd.ProcessState.ExitCode()), err
		}
	}
	out(true)
	cacheDir := os.TempDir()
	if ucd, err := os.UserCacheDir(); err == nil {
		cacheDir = ucd
	}
	os.Setenv("WAZERO_COMPILATION_CACHE", cacheDir)
	rc, err = ffmpreg.Run(ctx, wasm.Args{
		Name:   bin,
		Stdin:  os.Stdin,
		Stdout: writer,
		Stderr: os.Stderr,
		Args:   args,
		Config: func(cfg wazero.ModuleConfig) wazero.ModuleConfig {
			for _, kv := range os.Environ() {
				i := strings.IndexByte(kv, '=')
				if i < 1 {
					continue
				}
				cfg = cfg.WithEnv(kv[:i], kv[i+1:])
			}
			fscfg := wazero.NewFSConfig()

			fscfg = fscfg.WithDirMount(root, "/")
			return cfg.WithFSConfig(fscfg)
		},
	})
	// Для exec не требуется а после ffmpreg.Run нужен flush
	if bw, ok := writer.(*bufio.Writer); ok {
		bw.Flush()
	}
	return
}

func probe(dir, base string, video bool) (audio string, lines []string, audioOnly bool) {
	log.Println(filepath.Join(dir, base))
	args := []string{
		"-hide_banner",
		"-v", "error",
	}
	if video {
		args = append(args,
			"-select_streams", "v:0",
		)
	}
	args = append(args,
		"-show_entries", "format=format_name",
		"-show_entries", "stream=codec_name,codec_type,bit_rate,sample_fmt,width,height,r_frame_rate,profile,level:stream_disposition=attached_pic",
	)
	args = append(args,
		"-of", "default=noprint_wrappers=1",
		"./"+base,
	)
	var spy bytes.Buffer

	rc, err := run(ctx, bufio.NewWriter(&spy), ffprobe, dir, args...)
	if err != nil {
		log.Println("ошибка", err, "код завершения", ffprobe, rc)
		return
	}
	br := "bit_rate="
	var streamCodec string
	var videos, covers int
	has := make(map[string]bool)
	for _, field := range strings.Fields(spy.String()) {
		switch field {
		case "codec_type=audio":
			if audio == "" {
				audio = streamCodec
			}
			continue
		case "codec_type=video":
			videos++
			if video {
				audio = streamCodec
			}
			continue
		case "DISPOSITION:attached_pic=1":
			covers++
			continue
		case "DISPOSITION:attached_pic=0":
			continue
		}
		if codec, ok := strings.CutPrefix(field, "codec_name="); ok {
			streamCodec = codec
		}
		if has[field] {
			continue
		}
		has[field] = true
		switch {
		case strings.Contains(field, "=0"):
			continue
		case strings.Contains(field, "=N/A"):
			continue
		case strings.Contains(field, "=unknown"):
			continue
		case strings.HasPrefix(field, br):
			val := strings.TrimPrefix(field, br)
			if i, err := strconv.Atoi(val); err == nil {
				field = fmt.Sprintf(br+"%d kb/s", i/1000)
			}
		}
		lines = append(lines, field)
	}
	audioOnly = !video && audio != "" && videos == covers
	lines = append(lines, probeA(filepath.Join(dir, base), true)...)
	fmt.Println(lines)
	return
}

func renderMedia(file string, replace bool, args ...string) bool {
	dir := filepath.Dir(file)
	tmp, err := os.CreateTemp(dir, ".drt-media-*"+Ext(file))
	if err != nil {
		log.Println("Не удалось создать файл", file, err)
		return false
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Close(); err != nil {
		log.Println("Не удалось создать файл", file, err)
		return false
	}
	args = append([]string{"-hide_banner", "-v", "error", "-nostdin", "-y"}, args...)
	rc, err := run(ctx, os.Stdout, ffmpeg, dir, append(args, filepath.Base(tmp.Name()))...)
	if err == nil && rc == 0 {
		var f *os.File
		f, err = open(tmp.Name())
		if err == nil {
			f.Close()
		}
		if replace && err == nil {
			var info os.FileInfo
			info, err = os.Stat(file)
			if err == nil {
				err = os.Chmod(tmp.Name(), info.Mode().Perm())
			}
			if err == nil {
				err = os.Chtimes(tmp.Name(), info.ModTime(), info.ModTime())
			}
		}
		if err == nil {
			err = os.Rename(tmp.Name(), file)
		}
	}
	if err != nil || rc != 0 {
		log.Println("Не удалось записать файл", file, err, "код завершения", rc)
		return false
	}
	log.Println("Записан", file)
	return true
}

func spectrumPic(file string) (string, bool) {
	pic := file + ".png"
	if !needsExport(pic, file) {
		return pic, true
	}
	// Keep the FFT size a power of two for mono and stereo on FFmpeg 5.1.
	ok := renderMedia(pic, false, "-i", "./"+filepath.Base(file),
		"-filter_complex", "[0:a:0]aformat=channel_layouts=mono|stereo,showspectrumpic=s=1280x1024:mode=separate:fscale=log,scale=1280:720,setsar=1[v]",
		"-map", "[v]", "-frames:v", "1", "-update", "1")
	return pic, ok
}

func spectrumCover(file, pic string) {
	var format []string
	switch Ext(file) {
	case dotMP3:
		format = []string{"-id3v2_version", "3"}
	case dotFLAC, ".m4a", ".m4b", dotMP4:
	case ".aif", ".aiff":
		format = []string{"-write_id3v2", "1"}
	default:
		return
	}
	dir, base := filepath.Dir(file), filepath.Base(file)
	if png, err := os.ReadFile(pic); err == nil {
		var cover bytes.Buffer
		rc, err := run(ctx, bufio.NewWriter(&cover), ffmpeg, dir,
			"-hide_banner", "-v", "quiet", "-nostdin", "-i", "./"+base,
			"-map", "0:v:0?", "-an", "-frames:v", "1", "-c:v", "copy", "-f", "image2pipe", "-")
		if err == nil && rc == 0 && bytes.Equal(cover.Bytes(), png) {
			return
		}
	}
	args := []string{"-i", "./" + filepath.Base(file), "-i", "./" + filepath.Base(pic),
		"-map", "0:a", "-map", "1:v:0", "-c", "copy", "-disposition:v:0", "attached_pic",
		"-metadata:s:v:0", "comment=Cover (front)"}
	renderMedia(file, true, append(args, format...)...)
}

func spectrumVideo(file, audio, pic string) {
	out := file + dotMP4
	if !needsExport(out, file, pic) {
		return
	}
	codec := "alac"
	switch audio {
	case "mp3", "aac", "alac":
		codec = "copy"
	}
	renderMedia(out, false,
		"-loop", "1", "-framerate", "10", "-i", "./"+filepath.Base(pic), "-i", "./"+filepath.Base(file),
		"-map", "0:v:0", "-map", "1:a:0", "-c:v", "libx264", "-preset", "veryfast",
		"-tune", "stillimage,zerolatency", "-pix_fmt", "yuv420p", "-c:a", codec, "-shortest", "-movflags", "+faststart")
}
