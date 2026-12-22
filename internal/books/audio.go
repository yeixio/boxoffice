package books

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yeixio/boxoffice/internal/audible"
	"github.com/yeixio/boxoffice/internal/store"
)

// AudioAge is how long an audiobook's narrators and length are kept
// before they're looked up again.
const AudioAge = 30 * 24 * time.Hour

// audioBatch is how many audiobooks one pass looks up; the rest wait for
// the next, a few hours on.
const audioBatch = 200

// audioExts are the files an audiobook's folder is timed from.
var audioExts = []string{".m4b", ".m4a", ".mp3", ".flac", ".ogg", ".oga", ".opus", ".aac", ".wma", ".wav"}

// FileInfo is what's read from an audiobook's file: how long it runs, in
// seconds, and the narrator its tags name, if any.
type FileInfo struct {
	Seconds  float64
	Narrator string
}

// audioAll looks up the narrators and length of audiobooks that are
// wanted or on disk and have none yet, or whose are a month old, and
// times the copies on disk that haven't been. It only runs while
// Audiobooks is turned on.
func (s *Service) audioAll(ctx context.Context) {
	if s.on(ctx, store.Audiobook) != nil {
		return
	}
	bs, err := s.Store.AudiobooksToDetail(ctx, time.Now().Add(-AudioAge), audioBatch)
	if err != nil {
		s.log().Warn("listing audiobooks to look up", "err", err)
		return
	}
	names := map[int64]string{}
	for _, b := range bs {
		if ctx.Err() != nil {
			return
		}
		name, ok := names[b.AuthorID]
		if !ok {
			a, err := s.Store.Author(ctx, b.AuthorID)
			if err != nil {
				continue
			}
			name, names[b.AuthorID] = a.Name, a.Name
		}
		if err := s.Audio(ctx, b, name); err != nil {
			// Audible or Audnexus isn't answering: the rest wait for the
			// next pass rather than each failing in turn.
			s.log().Warn("looking up an audiobook's narrators and length", "book", b.Title, "err", err)
			return
		}
	}
}

// Audio looks up one audiobook's narrators and length, and times the copy
// on disk when it hasn't been at its size. Not finding the book isn't an
// error: it's noted, and looked for again in a month.
func (s *Service) Audio(ctx context.Context, b store.Book, author string) error {
	var file FileInfo
	if b.AudiobookFile != nil && !b.DiskTimed() {
		var err error
		if file, err = s.timeAudiobook(ctx, b.AudiobookFile.Path); err != nil {
			s.log().Debug("couldn't time an audiobook on disk", "book", b.Title, "err", err)
		} else if err := s.Store.SetBookDiskLength(ctx, b.ID, int64(file.Seconds+0.5), b.AudiobookFile.Size); err != nil {
			return err
		}
	}
	if b.AudioAt.After(time.Now().Add(-AudioAge)) {
		return nil
	}
	d := store.AudioDetails{}
	if s.Audible != nil {
		found, err := s.Audible.Find(ctx, b.Title, author)
		if err != nil && !errors.Is(err, audible.ErrNotFound) {
			return err
		}
		d = store.AudioDetails{ASIN: found.ASIN, Narrators: found.Narrators, Minutes: found.Minutes, Abridged: found.Abridged}
	}
	// The copy's own tags name the narrator when the catalogue doesn't
	// know the book.
	if len(d.Narrators) == 0 && file.Narrator != "" {
		d.Narrators = splitNames(file.Narrator)
	}
	return s.Store.SetBookAudio(ctx, b.ID, d)
}

// timeAudiobook adds up how long an audiobook's files run: the file
// itself, or every audio file in its folder and the folders under it.
func (s *Service) timeAudiobook(ctx context.Context, path string) (FileInfo, error) {
	probe := s.ProbeAudio
	if probe == nil {
		ffprobe, err := exec.LookPath("ffprobe")
		if err != nil {
			return FileInfo{}, errors.New("ffprobe isn't installed")
		}
		probe = func(ctx context.Context, file string) (FileInfo, error) { return ProbeAudio(ctx, ffprobe, file) }
	}
	var files []string
	st, err := os.Stat(path)
	if err != nil {
		return FileInfo{}, err
	}
	if !st.IsDir() {
		files = []string{path}
	} else {
		err := filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && slices.Contains(audioExts, strings.ToLower(filepath.Ext(p))) {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return FileInfo{}, err
		}
	}
	if len(files) == 0 {
		return FileInfo{}, errors.New("no audio files in it")
	}
	slices.Sort(files)
	var total FileInfo
	for _, f := range files {
		if ctx.Err() != nil {
			return FileInfo{}, ctx.Err()
		}
		info, err := probe(ctx, f)
		if err != nil {
			return FileInfo{}, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		total.Seconds += info.Seconds
		if total.Narrator == "" {
			total.Narrator = info.Narrator
		}
	}
	return total, nil
}

// ProbeAudio reads how long an audio file runs and the narrator its tags
// name, with ffprobe.
func ProbeAudio(ctx context.Context, ffprobe, path string) (FileInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-show_entries", "format=duration:format_tags", "-of", "json", "-i", path).Output()
	if err != nil {
		return FileInfo{}, fmt.Errorf("ffprobe: %w", err)
	}
	return ParseAudioProbe(out)
}

// ParseAudioProbe reads ffprobe's answer about an audio file. The
// narrator is the "narrator" tag, or else "composer", which is where
// Audible's own files and most audiobook tools put it.
func ParseAudioProbe(out []byte) (FileInfo, error) {
	var r struct {
		Format struct {
			Duration string            `json:"duration"`
			Tags     map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return FileInfo{}, err
	}
	sec, _ := strconv.ParseFloat(r.Format.Duration, 64)
	info := FileInfo{Seconds: sec}
	tags := map[string]string{}
	for k, v := range r.Format.Tags {
		tags[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	for _, k := range []string{"narrator", "narratedby", "©nrt", "composer"} {
		if v := tags[k]; v != "" {
			info.Narrator = v
			break
		}
	}
	return info, nil
}

// splitNames splits "A, B & C" or "A; B and C" into names.
func splitNames(s string) []string {
	s = strings.NewReplacer(";", ",", " & ", ",", " and ", ",", "/", ",").Replace(s)
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.Join(strings.Fields(n), " "); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
