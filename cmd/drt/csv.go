package main

import (
	"encoding/csv"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

func resolveCSVReader(input io.Reader) *csv.Reader {
	reader := csv.NewReader(transform.NewReader(input, unicode.BOMOverride(unicode.UTF8.NewDecoder())))
	// Resolve can emit literal quotes inside quoted multiline fields.
	reader.LazyQuotes = true
	return reader
}

type ATT struct {
	album   string
	title   string
	tags    Tags
	out     bool
	audio   string
	parent  string
	cleared Tags
}

type Row struct {
	head map[string]int
	vals []string
}

func newRow(vals []string) *Row {
	if len(vals) == 0 {
		return nil
	}
	row := Row{head: make(map[string]int, len(vals))}
	for k, v := range vals {
		// log.Println(k, v)
		row.head[v] = k
	}
	return &row
}

func (r Row) val(key string) (val string) {
	if i, ok := r.head[key]; ok && len(r.vals) > i {
		return r.vals[i]
	}
	return
}

func needsExport(output string, inputs ...string) bool {
	result, err := os.Stat(output)
	if err != nil || result.Size() == 0 {
		return true
	}
	for _, input := range inputs {
		if info, err := os.Stat(input); err == nil && info.ModTime().After(result.ModTime()) {
			return true
		}
	}
	return false
}

func (t *Tags) timeLine(album, in, title, a, fileCSV string, updateTags bool, probes ...string) []string {
	res, err := open(title)
	if err == nil {
		// Не csv
		title = filepath.Base(title)
		title = trimExt(title)
	}
	b := func(e string) string {
		return title + e
	}
	p := func(e string) string {
		return filepath.Join(in, b(e))
	}
	if err != nil {
		// csv
		if watcher != nil {
			defer func() {
				if !slices.Contains(watcher.WatchList(), in) {
					err := watcher.Add(in)
					if err != nil {
						log.Println("Слежу за", in, err)
					}
				}
			}()
			if slices.Contains(watcher.WatchList(), in) {
				err := watcher.Remove(in)
				if err != nil {
					log.Println("Не слежу за", in, err)
				}
			}
		}
		for _, e := range dots[1:] {
			res, err = open(p(e))
			if err == nil {
				break
			}
		}
		if err != nil {
			log.Println("Жду появления", p(".*"))
			futures.Store(p(""), fileCSV)
			return nil
		} else {
			futures.Delete(p(""))
		}
	}
	resName := res.Name()
	res.Close()
	// Заменяю!
	base := filepath.Base(resName)
	e := Ext(resName)
	timeline := fileCSV != ""
	if timeline {
		a, probes, _ = probe(in, base, false)
	}
	rawAC3 := a == "ac3" && slices.Contains(probes, "format_name=ac3")
	outs := []string{resName}
	switch a {
	case "ac3":
		if rawAC3 && e != dotMP4 {
			mp4 := p(dotMP4)
			info, err := os.Lstat(mp4)
			if os.IsNotExist(err) || (err == nil && info.Mode().IsRegular() && info.Size() == 0) {
				outs = append(outs, mp4)
			} else {
				if err == nil && info.Mode().IsRegular() {
					media, err := coverProbe(mp4)
					if err == nil && len(media.Streams) > 0 && media.Streams[0].Type == "audio" && media.Streams[0].Codec == "ac3" &&
						!slices.ContainsFunc(media.Streams[1:], func(stream coverStream) bool {
							return stream.Disposition["attached_pic"] == 0
						}) {
						outs = append(outs, mp4)
					}
				}
				if len(outs) == 1 {
					log.Println("Не заменяю существующий файл", mp4)
				}
			}
		}
	case "pcm_f32le", "pcm_s16le", "pcm_s24le", "pcm_s32le":
		switch e {
		case dotMOV, dotMXF, dotAVI:
			outs = append(outs, p(dotMP4), p(dotFLAC))
		default:
			outs = append(outs, p(dotFLAC))
		}
	case "flac", "alac":
		if e != dotFLAC {
			outs = append(outs, p(dotFLAC))
		}
	}
	if e != dotMP3 {
		outs = append(outs, p(dotMP3))
	}

	created := make(map[string]bool)
	if len(probes) > 0 {
		for _, file := range outs[1:] {
			if !needsExport(file, resName) {
				continue
			}
			args := []string{"-i", "./" + base}
			switch Ext(file) {
			case dotMP4:
				if rawAC3 {
					args = append(args, "-map", "0:a:0", "-c:a", "copy")
				} else {
					args = append(args, "-c:v", "copy", "-c:a", "flac", "-strict", "experimental")
				}
			case dotFLAC:
				if a == "flac" {
					args = append(args, "-vn", "-c:a", "copy")
				} else {
					args = append(args, "-vn", "-compression_level", "12")
				}
			case dotMP3:
				if a == "mp3" {
					args = append(args, "-vn", "-c:a", "copy")
				} else {
					if a == "ac3" {
						args = append([]string{"-drc_scale", "0"}, args...)
					}
					filter, ok := mp3Filter(in, args, a == "ac3")
					if !ok {
						continue
					}
					args = append(args, "-map", "0:a:0", "-af", filter, "-q", "0", "-joint_stereo", "0")
				}
			}
			if renderMedia(file, false, args...) {
				created[file] = true
				if Ext(file) == dotMP4 && !rawAC3 {
					defer sources.Delete(resName)
				}
			}
		}
	}

	if timeline {
		t.print(2, title+dotCSV, false)
		t.parse(album, title)
	} else {
		t.parse(album, fileTitle(resName))
	}
	if timeline && argsTags {
		tags := newTags(etc...)
		delete(tags, "==")
		t.set("Из командной строки", tags)
	}
	cover := coverValue(*t)
	for i, file := range outs {
		f, err := open(file)
		if err == nil {
			f.Close()
			v, _ := sources.LoadOrStore(file, &ATT{})
			att := v.(*ATT)

			att.album = album
			att.title = title
			att.out = i > 0
			if i > 0 {
				att.audio, _, _ = probe(filepath.Dir(file), filepath.Base(file), false)
			} else {
				att.audio = a
			}
			att.parent = fileCSV
			sources.Store(file, att)

			if (updateTags || created[file]) && !(rawAC3 && i == 0) {
				info, _ := os.Stat(file)
				t.write(file)
				if !created[file] && info != nil {
					if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
						log.Println("Не удалось сохранить дату файла", file, err)
					}
				}
				if timeline {
					if pic, ok := selectCover(file, cover, false, false); ok {
						writeCover(file, pic)
					}
				}
			}

			att.readTags(file)
			sources.Store(file, att)

		}
	}
	return outs[1:]
}
