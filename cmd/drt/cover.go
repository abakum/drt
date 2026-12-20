package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/abakum/go-taglib"
	"github.com/bogem/id3v2/v2"
)

type coverStream struct {
	Index       int
	Codec       string `json:"codec_name"`
	CodecTag    string `json:"codec_tag_string"`
	Type        string `json:"codec_type"`
	ExtraHash   string `json:"extradata_hash"`
	Disposition map[string]int
	Tags        map[string]string
}

func isQuickTimeCode(stream coverStream) bool {
	return stream.Type == "data" && stream.CodecTag == "tmcd"
}

type coverMedia struct {
	Streams  []coverStream
	Chapters []struct {
		Start string `json:"start_time"`
		End   string `json:"end_time"`
		Tags  map[string]string
	}
	Format struct {
		Name string `json:"format_name"`
		Tags map[string]string
	}
}

func coverOutput(bin, dir string, args ...string) ([]byte, error) {
	var out bytes.Buffer
	rc, err := runFF(ctx, bufio.NewWriter(&out), bin, dir, true, args...)
	if err != nil || rc != 0 {
		return nil, fmt.Errorf("%s: exit %d: %v", bin, rc, err)
	}
	return out.Bytes(), nil
}

func coverProbe(file string) (coverMedia, error) {
	var media coverMedia
	out, err := coverOutput(ffprobe, filepath.Dir(file), "-v", "error", "-protocol_whitelist", "file",
		"-show_format", "-show_streams", "-show_chapters", "-show_data_hash", "sha256", "-of", "json", "./"+filepath.Base(file))
	if err == nil {
		err = json.Unmarshal(out, &media)
	}
	return media, err
}

func mediaTag(tags map[string]string, key string) string {
	for k, v := range tags {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func imageDigest(pic string) (string, error) {
	f, err := os.Open(pic)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}

func sameCoverPixels(a, b []byte) bool {
	first, _, err := image.Decode(bytes.NewReader(a))
	if err != nil {
		return false
	}
	second, _, err := image.Decode(bytes.NewReader(b))
	if err != nil || first.Bounds() != second.Bounds() {
		return false
	}
	for y := first.Bounds().Min.Y; y < first.Bounds().Max.Y; y++ {
		for x := first.Bounds().Min.X; x < first.Bounds().Max.X; x++ {
			r, g, b, a := first.At(x, y).RGBA()
			r2, g2, b2, a2 := second.At(x, y).RGBA()
			if r != r2 || g != g2 || b != b2 || a != a2 {
				return false
			}
		}
	}
	return true
}

func coverFrame(dir, input, stream string, copyFrame bool) ([]byte, error) {
	args := []string{"-v", "error", "-nostdin", "-protocol_whitelist", "file", "-i", input,
		"-map", stream, "-frames:v", "1"}
	if copyFrame {
		args = append(args, "-c:v", "copy")
	} else {
		args = append(args, "-c:v", "png", "-threads:v", "1")
	}
	return coverOutput(ffmpeg, dir, append(args, "-f", "image2pipe", "-")...)
}

type coverImage struct {
	path string
	png  []byte
}

func isCoverImage(file string, explicit bool) bool {
	return readCoverImage(file, explicit).path != ""
}

func readCoverImage(file string, explicit bool) coverImage {
	info, err := coverProbe(file)
	if err != nil || len(info.Streams) != 1 || info.Streams[0].Type != "video" {
		return coverImage{}
	}
	format := info.Format.Name
	if !(strings.HasSuffix(format, "_pipe") || format == "image2" || format == "ico" ||
		explicit && (format == "gif" || format == "apng")) {
		return coverImage{}
	}
	frame, err := coverFrame(filepath.Dir(file), "./"+filepath.Base(file), "0:v:0", false)
	if err != nil || len(frame) == 0 {
		return coverImage{}
	}
	return coverImage{file, frame}
}

func selectCover(file, explicit string, converting, generate bool) (coverImage, bool) {
	media, err := os.Stat(file)
	if err != nil || !media.Mode().IsRegular() {
		return coverImage{}, false
	}
	dir, base := filepath.Dir(file), filepath.Base(file)
	read := func(pic string, explicit bool) coverImage {
		info, err := os.Stat(pic)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || os.SameFile(media, info) {
			return coverImage{}
		}
		return readCoverImage(pic, explicit)
	}
	if explicit != "" {
		if !filepath.IsAbs(explicit) {
			explicit = filepath.Join(dir, explicit)
		}
		if image := read(explicit, true); image.path != "" {
			return image, true
		}
		log.Println("Cover: не удалось прочитать изображение", explicit, "для", file)
		return coverImage{}, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Println("Cover:", err)
		return coverImage{}, false
	}
	var seen = make(map[string]bool)
	for _, stem := range []string{base, trimExt(base), "cover"} {
		if seen[stem] {
			continue
		}
		seen[stem] = true
		for _, ext := range []string{".png", ".jpg", ".jpeg", ""} {
			for _, entry := range entries {
				name := entry.Name()
				if trimExt(name) != stem || name == stem || entry.IsDir() {
					continue
				}
				actual := Ext(name)
				if actual == dotCSV {
					continue
				}
				if ext != actual && (ext != "" || actual == ".png" || actual == ".jpg" || actual == ".jpeg") {
					continue
				}
				pic := filepath.Join(dir, name)
				if converting && name == base+".png" && needsExport(pic, file) {
					continue
				}
				if image := read(pic, false); image.path != "" {
					return image, true
				}
			}
		}
	}
	if converting && generate {
		if info, err := os.Lstat(file + ".png"); err == nil {
			if !info.Mode().IsRegular() {
				log.Println("Cover: не перезаписываю", file+".png")
				return coverImage{}, false
			}
			if !needsExport(file+".png", file) {
				log.Println("Cover: повреждённое изображение", file+".png")
				return coverImage{}, false
			}
		}
		if path, ok := spectrumPic(file); ok {
			if data, err := os.ReadFile(path); err == nil {
				return coverImage{path, data}, true
			} else {
				log.Println("Cover:", err)
			}
		}
	}
	return coverImage{}, false
}

func applyCover(file, explicit string, clear, converting, generate bool) (coverImage, bool) {
	if pic, ok := selectCover(file, explicit, converting, generate && !clear); ok {
		return pic, true
	}
	if clear {
		if writeCover(file, coverImage{}) && converting {
			fmt.Println(coverTag + "=")
		}
	}
	return coverImage{}, false
}

// Stage the decoded frame where both native FFmpeg and WASM can read it.
func prepareCover(file string, data []byte) (string, func(), error) {
	tmp, err := os.CreateTemp(filepath.Dir(file), ".drt-cover-*.png")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.Remove(tmp.Name()) }
	_, err = tmp.Write(data)
	closeErr := tmp.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return "./" + filepath.Base(tmp.Name()), cleanup, nil
}

func mediaHasNoCover(file string) bool {
	media, err := coverProbe(file)
	if err != nil || len(media.Streams) == 0 {
		return false
	}
	muxer := coverMuxer(media.Format.Name, Ext(file))
	switch muxer {
	case "mp3", "aiff", "flac", "mp4", "matroska":
	case "ogg":
		if len(media.Streams) != 1 || media.Streams[0].Type != "audio" ||
			!slices.Contains([]string{"vorbis", "opus", "flac", "speex"}, media.Streams[0].Codec) {
			return false
		}
	default:
		return false
	}
	var hasMedia bool
	for _, stream := range media.Streams {
		if stream.Disposition["attached_pic"] != 0 {
			return false
		}
		hasMedia = hasMedia || stream.Type == "audio" || stream.Type == "video"
	}
	return hasMedia
}

func nativeCover(media coverMedia, matroska bool) (int, error) {
	var front, untyped []int
	for _, stream := range media.Streams {
		if stream.Disposition["attached_pic"] != 1 {
			continue
		}
		if matroska {
			name := strings.ToLower(mediaTag(stream.Tags, "filename"))
			if name == "cover.png" || name == "cover.jpg" || name == "cover.jpeg" {
				front = append(front, stream.Index)
			}
			continue
		}
		switch strings.ToLower(mediaTag(stream.Tags, "comment")) {
		case "cover (front)", "front cover":
			front = append(front, stream.Index)
		case "", "other":
			untyped = append(untyped, stream.Index)
		}
	}
	if len(front) == 1 {
		return front[0], nil
	}
	if len(front) > 1 || len(untyped) > 1 {
		return -1, fmt.Errorf("неоднозначная лицевая обложка")
	}
	if len(untyped) == 1 {
		return untyped[0], nil
	}
	return -1, nil
}

func preservedMedia(before, after coverMedia, old, next int, removedTimecodes ...coverStream) bool {
	if !reflect.DeepEqual(before.Chapters, after.Chapters) {
		return false
	}
	for key, val := range before.Format.Tags {
		switch strings.ToLower(key) {
		case "encoder", "major_brand", "minor_version", "compatible_brands":
			continue
		}
		if mediaTag(after.Format.Tags, key) != val {
			return false
		}
	}
	streams := func(media coverMedia, skip int) []coverStream {
		var result []coverStream
		for _, stream := range media.Streams {
			if stream.Index != skip {
				result = append(result, stream)
			}
		}
		return result
	}
	a, b := streams(before, old), streams(after, next)
	if len(a) != len(b) {
		return false
	}
	// Some muxers reorder attached pictures relative to regular streams.
	order := func(a, b coverStream) int { return a.Disposition["attached_pic"] - b.Disposition["attached_pic"] }
	slices.SortStableFunc(a, order)
	slices.SortStableFunc(b, order)
	videoCount := 0
	for _, stream := range a {
		if stream.Type == "video" && stream.Disposition["attached_pic"] == 0 {
			videoCount++
		}
	}
	for i, stream := range a {
		other := b[i]
		if stream.Codec != other.Codec || stream.Type != other.Type || stream.ExtraHash != other.ExtraHash ||
			(stream.Type == "data" && stream.CodecTag != other.CodecTag) ||
			!reflect.DeepEqual(stream.Disposition, other.Disposition) {
			return false
		}
		for key, val := range stream.Tags {
			if strings.EqualFold(key, "duration") || strings.EqualFold(key, "encoder") || strings.EqualFold(key, "metadata_block_picture") {
				continue
			}
			actual := mediaTag(other.Tags, key)
			// The MOV demuxer reports a referenced tmcd's timecode on the video stream.
			if actual == "" && val != "" && stream.Type == "video" && stream.Disposition["attached_pic"] == 0 &&
				videoCount == 1 && len(removedTimecodes) == 1 && strings.EqualFold(key, "timecode") &&
				mediaTag(removedTimecodes[0].Tags, key) == val {
				continue
			}
			if actual != val {
				return false
			}
		}
	}
	return true
}

func coverMuxer(format, ext string) string {
	switch {
	case format == "mp3", format == "aiff", format == "flac", format == "asf", format == "ogg":
		return format
	case strings.HasPrefix(format, "mov,") && slices.Contains([]string{".mp4", ".m4a", ".m4b", ".m4v"}, ext):
		return "mp4"
	case strings.HasPrefix(format, "mov,") && ext == ".mov":
		return "mov"
	case format == "matroska,webm" && ext == ".webm":
		return "webm"
	case format == "matroska,webm":
		return "matroska"
	default:
		return ""
	}
}

func writeCover(file string, image coverImage, quiet ...bool) bool {
	pic, cover := image.path, image.png
	original, err := os.Lstat(file)
	if err != nil || !original.Mode().IsRegular() {
		log.Println("Cover: не заменяю непрямой или специальный файл", file)
		return false
	}
	before, err := coverProbe(file)
	if err != nil || len(before.Streams) == 0 {
		log.Println("Cover: не удалось определить формат", file, err)
		return false
	}
	if before.Format.Name == "mp3" {
		if err := writeMP3Cover(file, original, image.png); err != nil {
			log.Println("Cover:", file, err)
			return false
		}
		if pic != "" && len(quiet) == 0 {
			fmt.Println(coverTag + "=" + pic)
		}
		return true
	}
	format := before.Format.Name
	muxer := coverMuxer(format, Ext(file))
	if muxer == "" {
		log.Println("Cover: нативная запись обложки не поддерживается", format, file)
		return false
	}
	options := []string{"-f", muxer}
	matroska, ogg := muxer == "matroska" || muxer == "webm", muxer == "ogg"
	switch muxer {
	case "aiff":
		options = append(options, "-write_id3v2", "1")
	}
	old, err := nativeCover(before, matroska)
	if err != nil {
		log.Println("Cover:", file, err)
		return false
	}
	remove := pic == ""
	if remove && old < 0 {
		return true
	}
	dir, base := filepath.Dir(file), "./"+filepath.Base(file)
	if !remove && old >= 0 {
		previous, err := coverFrame(dir, base, "0:"+strconv.Itoa(old), true)
		if err == nil && (bytes.Equal(cover, previous) || sameCoverPixels(cover, previous)) {
			if len(quiet) == 0 {
				fmt.Println(coverTag + "=" + pic)
			}
			return true
		}
	}
	var input string
	if !remove && !ogg {
		var cleanup func()
		input, cleanup, err = prepareCover(file, cover)
		if err != nil {
			log.Println("Cover:", file, err)
			return false
		}
		defer cleanup()
	}
	args := []string{"-protocol_whitelist", "file", "-i", base}
	if !remove && !matroska && !ogg {
		args = append(args, "-protocol_whitelist", "file", "-i", input)
	}
	inputEnd := len(args)
	args = append(args, "-map", "0", "-map_metadata", "0", "-map_chapters", "0", "-c", "copy")
	if old >= 0 {
		args = append(args, "-map", "-0:"+strconv.Itoa(old))
	}
	if remove {
		if ogg {
			args = append(args, "-metadata", "METADATA_BLOCK_PICTURE=", "-metadata:s:a", "METADATA_BLOCK_PICTURE=")
		}
	} else if ogg {
		if len(before.Streams) != 1 && (len(before.Streams) != 2 || old < 0) {
			log.Println("Cover: неоднозначный поток комментариев Ogg", file)
			return false
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(cover))
		if err != nil || uint64(len(cover)) > uint64(^uint32(0)) {
			log.Println("Cover: недопустимый блок изображения Ogg", pic, err)
			return false
		}
		var block bytes.Buffer
		for _, n := range []uint32{3, 9} {
			binary.Write(&block, binary.BigEndian, n)
		}
		block.WriteString("image/png")
		var depth, colors uint32
		switch cfg.ColorModel {
		case color.GrayModel:
			depth = 8
		case color.Gray16Model:
			depth = 16
		case color.RGBAModel, color.NRGBAModel:
			depth = 32
		case color.RGBA64Model, color.NRGBA64Model:
			depth = 64
		}
		if palette, ok := cfg.ColorModel.(color.Palette); ok {
			depth, colors = 8, uint32(len(palette))
		}
		for _, n := range []uint32{0, uint32(cfg.Width), uint32(cfg.Height), depth, colors, uint32(len(cover))} {
			binary.Write(&block, binary.BigEndian, n)
		}
		block.Write(cover)
		metadata, err := os.CreateTemp(dir, ".drt-cover-*.ffmeta")
		if err != nil {
			log.Println("Cover:", file, err)
			return false
		}
		defer os.Remove(metadata.Name())
		escape := strings.NewReplacer("\\", "\\\\", "=", "\\=", ";", "\\;", "#", "\\#", "\n", "\\\n", "\r", "\\\r")
		var text strings.Builder
		text.WriteString(";FFMETADATA1\nMETADATA_BLOCK_PICTURE=" + base64.StdEncoding.EncodeToString(block.Bytes()) + "\n")
		for _, stream := range before.Streams {
			if stream.Type == "audio" {
				for key, value := range stream.Tags {
					if !strings.EqualFold(key, "METADATA_BLOCK_PICTURE") {
						fmt.Fprintf(&text, "%s=%s\n", escape.Replace(key), escape.Replace(value))
					}
				}
			}
		}
		_, err = metadata.WriteString(text.String())
		closeErr := metadata.Close()
		if err != nil || closeErr != nil {
			log.Println("Cover:", file, err, closeErr)
			return false
		}
		args = append(slices.Concat(args[:inputEnd], []string{"-protocol_whitelist", "file", "-f", "ffmetadata", "-i", "./" + filepath.Base(metadata.Name())}, args[inputEnd:]), "-map_metadata:s:a:0", "1")
	} else if matroska {
		idx := len(before.Streams)
		if old >= 0 {
			idx--
		}
		prefix := "-metadata:s:" + strconv.Itoa(idx)
		args = append(args, "-attach", input, prefix, "filename=cover.png", prefix, "mimetype=image/png")
	} else {
		v := 0
		for _, stream := range before.Streams {
			if stream.Type == "video" && stream.Index != old {
				v++
			}
		}
		idx := strconv.Itoa(v)
		args = append(args, "-map", "1:v:0", "-disposition:v:"+idx, "attached_pic", "-metadata:s:v:"+idx, "comment=Cover (front)")
	}
	expected := before
	var removedTimecodes []coverStream
	var textTags map[string][]string
	check := func(tmp string) error {
		if len(removedTimecodes) > 0 {
			// The MP4 muxer does not copy all iTunes free-form tags.
			if err := taglib.WriteTags(tmp, textTags, taglib.DiffBeforeWrite|taglib.Clear); err != nil {
				return err
			}
			if got, err := taglib.ReadTags(tmp); err != nil || !reflect.DeepEqual(textTags, got) {
				return fmt.Errorf("не подтверждена сохранность текстовых тегов")
			}
		}
		after, err := coverProbe(tmp)
		if err != nil {
			return err
		}
		next, err := nativeCover(after, matroska)
		if err != nil || (next < 0) != remove || !preservedMedia(expected, after, old, next, removedTimecodes...) ||
			(len(removedTimecodes) > 0 && slices.ContainsFunc(after.Streams, isQuickTimeCode)) {
			return fmt.Errorf("не подтверждена нативная обложка или сохранность потоков, тегов и глав")
		}
		if !remove {
			actual, err := coverFrame(dir, "./"+filepath.Base(tmp), "0:"+strconv.Itoa(next), true)
			if err != nil || !bytes.Equal(cover, actual) {
				return fmt.Errorf("встроенная обложка не совпадает с выбранной картинкой")
			}
		}
		current, err := os.Lstat(file)
		if err != nil || !os.SameFile(original, current) || current.Size() != original.Size() || !current.ModTime().Equal(original.ModTime()) {
			return fmt.Errorf("исходный файл изменился во время записи обложки")
		}
		return nil
	}
	var diagnostics bytes.Buffer
	var capture *bytes.Buffer
	if muxer == "mp4" && slices.ContainsFunc(before.Streams, isQuickTimeCode) {
		capture = &diagnostics
	}
	ok := renderMediaChecked(file, true, check, capture, slices.Concat(args, options)...)
	if !ok && capture != nil && timecodeMuxError(diagnostics.String(), before.Streams, old) {
		textTags, err = taglib.ReadTags(file)
		if err != nil {
			log.Println("Cover: не удалось прочитать текстовые теги", file, err)
			return false
		}
		expected.Streams = nil
		for _, stream := range before.Streams {
			if isQuickTimeCode(stream) {
				removedTimecodes = append(removedTimecodes, stream)
				args = append(args, "-map", "-0:"+strconv.Itoa(stream.Index))
			} else {
				expected.Streams = append(expected.Streams, stream)
			}
		}
		ok = renderMediaChecked(file, true, check, nil, slices.Concat(args, options, []string{"-write_tmcd", "0"})...)
		if ok {
			log.Println("Cover: удалена дорожка QuickTime Time Code", file)
		}
	}
	if ok && !remove && len(quiet) == 0 {
		fmt.Println(coverTag + "=" + pic)
	}
	return ok
}

func timecodeMuxError(diagnostics string, streams []coverStream, oldCover int) bool {
	index := 0
	for _, stream := range streams {
		if stream.Index == oldCover {
			continue
		}
		if isQuickTimeCode(stream) {
			for _, line := range strings.Split(diagnostics, "\n") {
				_, suffix, found := strings.Cut(line, "Could not find tag for codec ")
				if found && strings.Contains(suffix, fmt.Sprintf(" in stream #%d,", index)) {
					return true
				}
			}
		}
		index++
	}
	return false
}

func writeMP3Cover(file string, original os.FileInfo, cover []byte) error {
	tags, err := taglib.ReadTags(file)
	if err != nil {
		return err
	}
	tag, err := id3v2.Open(file, id3v2.Options{Parse: true})
	if err != nil {
		return err
	}
	defer tag.Close()
	frames := tag.GetFrames("APIC")
	front, untyped := -1, -1
	frontCount, untypedCount := 0, 0
	for i, frame := range frames {
		if picture, ok := frame.(id3v2.PictureFrame); ok {
			switch picture.PictureType {
			case id3v2.PTFrontCover:
				front, frontCount = i, frontCount+1
			case id3v2.PTOther:
				untyped, untypedCount = i, untypedCount+1
			}
		}
	}
	if frontCount > 1 || (frontCount == 0 && untypedCount > 1) {
		return fmt.Errorf("неоднозначная лицевая обложка")
	}
	if front < 0 {
		front = untyped
	}
	if front < 0 && len(cover) == 0 {
		return nil
	}
	if front >= 0 && len(cover) > 0 {
		previous := frames[front].(id3v2.PictureFrame).Picture
		if bytes.Equal(cover, previous) || sameCoverPixels(cover, previous) {
			return nil
		}
	}
	frames = slices.Clone(frames)
	tag.DeleteFrames("APIC")
	for i, frame := range frames {
		if i != front {
			tag.AddFrame("APIC", frame)
		}
	}
	if len(cover) > 0 {
		tag.AddAttachedPicture(id3v2.PictureFrame{Encoding: id3v2.EncodingISO, MimeType: "image/png", PictureType: id3v2.PTFrontCover, Picture: cover})
	}
	src, err := os.Open(file)
	if err != nil {
		return err
	}
	defer src.Close()
	// Skip only the original ID3v2 block. Copy the MPEG audio and trailing tags verbatim.
	var header [10]byte
	if _, err := io.ReadFull(src, header[:]); err != nil {
		return err
	}
	var offset int64
	if string(header[:3]) == "ID3" {
		if (header[3] != 3 && header[3] != 4) || header[5] != 0 {
			return fmt.Errorf("неподдерживаемый заголовок ID3v2")
		}
		for _, b := range header[6:] {
			if b >= 128 {
				return fmt.Errorf("некорректный размер ID3v2")
			}
			offset = offset<<7 | int64(b)
		}
		offset += int64(len(header))
	}
	if offset >= original.Size() {
		return fmt.Errorf("в MP3 отсутствуют аудиоданные")
	}
	if _, err := src.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".drt-media-*.mp3")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tag.WriteTo(tmp)
	if err == nil {
		_, err = io.Copy(tmp, src)
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if got, err := taglib.ReadTags(tmp.Name()); err != nil || !reflect.DeepEqual(tags, got) {
		return fmt.Errorf("не подтверждена сохранность тегов MP3: %v", err)
	}
	if err := os.Chmod(tmp.Name(), original.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Chtimes(tmp.Name(), original.ModTime(), original.ModTime()); err != nil {
		return err
	}
	if current, err := os.Lstat(file); err != nil || !os.SameFile(original, current) || current.Size() != original.Size() || !current.ModTime().Equal(original.ModTime()) {
		return fmt.Errorf("исходный файл изменился во время записи обложки")
	}
	src.Close()
	tag.Close()
	return os.Rename(tmp.Name(), file)
}
