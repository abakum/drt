package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

func mp3Filter(dir string, input []string, ac3 bool) (string, bool) {
	format := "aformat=sample_fmts=fltp:channel_layouts=stereo"
	if !ac3 {
		format += "|mono"
	}
	const peakKey = "lavfi.astats.Overall.Peak_level"
	var report bytes.Buffer
	args := append([]string{"-hide_banner", "-v", "error", "-nostdin"}, input...)
	args = append(args, "-map", "0:a:0", "-af", format+
		",astats=metadata=1:measure_perchannel=none:measure_overall=Peak_level,ametadata=mode=print:key="+peakKey+":file=-",
		"-f", "null", "-")
	rc, err := run(ctx, &report, ffmpeg, dir, args...)
	if err != nil || rc != 0 {
		log.Println("Не удалось измерить пик для MP3", err, "код завершения", rc)
		return "", false
	}
	// astats reports a running peak; the last value covers the entire input.
	output := report.String()
	key := peakKey + "="
	i := strings.LastIndex(output, key)
	if i < 0 {
		log.Println("Не удалось прочитать пик для MP3")
		return "", false
	}
	value, _, _ := strings.Cut(output[i+len(key):], "\n")
	peak, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsNaN(peak) || math.IsInf(peak, 1) {
		log.Println("Не удалось прочитать пик для MP3", value)
		return "", false
	}
	if math.IsInf(peak, -1) {
		return format, true
	}
	return format + ",volume=" + strconv.FormatFloat(-1-peak, 'f', 6, 64) + "dB", true
}

func ffFallbackLink(bin, dir, ext string) string {
	if _, err := exec.LookPath(bin); err == nil || errors.Is(err, exec.ErrDot) {
		return ""
	}
	return filepath.Join(dir, bin+ext)
}

func run(ctx context.Context, writer io.Writer, bin, root string, args ...string) (rc uint32, err error) {
	return runFF(ctx, writer, bin, root, false, args...)
}

func runFF(ctx context.Context, writer io.Writer, bin, root string, errorsOnly bool, args ...string) (uint32, error) {
	return runFFWithDiagnostics(ctx, writer, bin, root, errorsOnly, nil, args...)
}

func runFFWithDiagnostics(ctx context.Context, writer io.Writer, bin, root string, errorsOnly bool, capture io.Writer, args ...string) (rc uint32, err error) {
	usingWASM := true
	var diagnostics bytes.Buffer
	var stderr io.Writer = os.Stderr
	if errorsOnly {
		stderr = &diagnostics
	}
	if capture != nil {
		stderr = io.MultiWriter(stderr, capture)
	}
	qArgs := []string{bin}
	if errorsOnly {
		defer func() {
			if err != nil || rc != 0 {
				if usingWASM {
					log.Output(3, "Использую встроенный "+bin+" v5.1.6 wasm")
				}
				log.Output(3, strings.Join(qArgs, " "))
				_, _ = os.Stderr.Write(diagnostics.Bytes())
			}
		}()
	}
	if bw, ok := writer.(*bufio.Writer); ok {
		defer func() {
			if flushErr := bw.Flush(); err == nil {
				err = flushErr
			}
		}()
	}
	for _, arg := range args {
		if strings.Contains(arg, " ") {
			arg = `"` + arg + `"`
		}
		qArgs = append(qArgs, arg)
	}
	out := func(wasm bool) {
		if errorsOnly {
			return
		}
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
			usingWASM = false
			out(false)

			cmd := exec.CommandContext(ctx, lp, args...)
			cmd.Dir = root
			cmd.Stdin = os.Stdin
			cmd.Stdout = writer
			cmd.Stderr = stderr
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
		Stderr: stderr,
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
	return renderMediaChecked(file, replace, nil, nil, args...)
}

func renderMediaChecked(file string, replace bool, check func(string) error, failedOutput *bytes.Buffer, args ...string) bool {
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
	var capture io.Writer
	if failedOutput != nil {
		capture = failedOutput
	}
	rc, err := runFFWithDiagnostics(ctx, os.Stdout, ffmpeg, dir, false, capture, append(args, filepath.Base(tmp.Name()))...)
	if failedOutput != nil && rc == 0 {
		failedOutput.Reset()
	}
	if err == nil && rc == 0 {
		var f *os.File
		f, err = open(tmp.Name())
		if err == nil {
			f.Close()
		}
		if err == nil && check != nil {
			err = check(tmp.Name())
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

func spectrumVideo(file, audio string, image coverImage) {
	pic := image.path
	out := file + dotMP4
	digest, err := imageDigest(pic)
	if err != nil {
		log.Println("Не удалось прочитать обложку", pic, err)
		return
	}
	if !needsExport(out, file, pic) {
		if info, err := coverProbe(out); err == nil {
			previous := mediaTag(info.Format.Tags, "drt_cover_sha256")
			if (audio != "ac3" || slices.ContainsFunc(info.Streams, func(stream coverStream) bool {
				return stream.Type == "audio" && stream.Codec == "ac3"
			})) && (previous == digest || (previous == "" && pic == file+".png")) {
				return
			}
		}
	}
	input, cleanup, err := prepareCover(file, image.png)
	if err != nil {
		log.Println("Не удалось открыть обложку", pic, err)
		return
	}
	defer cleanup()
	codec := "flac"
	switch audio {
	case "mp3", "aac", "alac", "flac", "ac3":
		codec = "copy"
	}
	args := []string{
		"-loop", "1", "-framerate", "10", "-i", input, "-i", "./" + filepath.Base(file),
		"-map", "0:v:0", "-map", "1:a:0", "-c:v", "libx264", "-preset", "veryfast",
		"-vf", "pad=ceil(iw/2)*2:ceil(ih/2)*2", "-tune", "stillimage,zerolatency", "-pix_fmt", "yuv420p", "-c:a", codec, "-shortest",
		"-metadata", "drt_cover_sha256=" + digest, "-movflags", "+faststart+use_metadata_tags",
	}
	if codec == "flac" || audio == "flac" {
		args = append(args, "-strict", "experimental")
	}
	renderMedia(out, false, args...)
}
