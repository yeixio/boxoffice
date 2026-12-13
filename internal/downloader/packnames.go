package downloader

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/yeixio/boxoffice/internal/store"
)

// Packs of several seasons ("Show S01-S07", "Show Seasons 1-3") usually
// keep each season in a folder of its own and name the videos by their
// place in the season and their title ("Season 3/05 - Title.mkv"), with
// no S03E05 in sight. These read that.

var (
	reSeasonRange = regexp.MustCompile(`(?i)(?:^|[\W_])(?:S(\d{1,2})[ ._]*(?:-|to|thru)[ ._]*S?(\d{1,2})|Seasons?[ ._-]?(\d{1,2})[ ._]*(?:-|to|thru|&|and)[ ._]*(\d{1,2}))(?:[\W_]|$)`)
	// A video named for its place in the season: "05 - Title", "E05",
	// "Episode 5 - Title", "305 Title" (season 3's fifth).
	reLeadNumber = regexp.MustCompile(`(?i)^(?:E|Ep|Episode)?[ ._-]*(\d{1,3})(?:[ ._-]+(.*))?$`)
	reEpTag      = regexp.MustCompile(`(?i)(?:^|[\W_])(?:E|Ep|Episode)[ ._-]?(\d{1,3})(?:[\W_]|$)`)
	// A part of a story told over several episodes: "Title (2)",
	// "Title, Part II", "Title Pt. 2".
	rePart = regexp.MustCompile(`(?i)[ ._,-]*(?:\((\d|i{1,3})\)|(?:part|pt\.?)[ ._-]*(\d|i{1,3}|one|two|three))[ ._-]*$`)
)

// releaseSeasons are the seasons a release is named for: one season
// (lo == hi), a run of them (lo < hi), or none known (0, 0).
func releaseSeasons(name string) (lo, hi int) {
	if _, n := episodeNumbers(name); len(n) > 0 {
		return 0, 0
	}
	if m := reSeasonRange.FindStringSubmatch(name); m != nil {
		a, b := m[1], m[2]
		if a == "" {
			a, b = m[3], m[4]
		}
		lo, _ = strconv.Atoi(a)
		hi, _ = strconv.Atoi(b)
		if lo > 0 && hi > lo {
			return lo, hi
		}
	}
	if m := reSeasonOnly.FindStringSubmatch(name); m != nil {
		n, _ := strconv.Atoi(m[1] + m[2])
		return n, n
	}
	return 0, 0
}

// folderSeason is the season a video's folder inside the download says
// it's from ("Season 03", "S03", "Show.S03.1080p"), nearest folder first,
// or 0.
func folderSeason(rel string) int {
	dirs := strings.Split(filepath.ToSlash(filepath.Dir(rel)), "/")
	for i := len(dirs) - 1; i >= 0; i-- {
		if dirs[i] == "." || dirs[i] == "" {
			continue
		}
		if lo, hi := releaseSeasons(dirs[i]); lo > 0 && lo == hi {
			return lo
		}
	}
	return 0
}

// splitPart takes a part number off the end of a title: "Emissary (2)"
// is part 2 of "Emissary". 0 when it names no part.
func splitPart(title string) (string, int) {
	m := rePart.FindStringSubmatchIndex(title)
	if m == nil {
		return title, 0
	}
	p := ""
	for i := 2; i < len(m); i += 2 {
		if m[i] >= 0 {
			p = strings.ToLower(title[m[i]:m[i+1]])
		}
	}
	n := map[string]int{"1": 1, "2": 2, "3": 3, "i": 1, "ii": 2, "iii": 3, "one": 1, "two": 2, "three": 3}[p]
	if n == 0 {
		return title, 0
	}
	return title[:m[0]], n
}

// byTitle finds the episode (or the run of a story's parts) a video's
// name gives the title of, among cands. The name may lead with the show's
// own name ("Show - Title"), so a title the name ends with counts too,
// when it's one episode's alone.
func byTitle(name string, cands []store.Episode) []store.Episode {
	base, part := splitPart(name)
	want := normalTitle(base)
	if want == "" {
		return nil
	}
	type cand struct {
		e     store.Episode
		title string
		part  int
	}
	var cs []cand
	for _, e := range cands {
		t, p := splitPart(e.Title)
		if t := normalTitle(t); t != "" {
			cs = append(cs, cand{e, t, p})
		}
	}
	pick := func(same func(string) bool) []store.Episode {
		var hits []cand
		for _, c := range cs {
			if same(c.title) {
				hits = append(hits, c)
			}
		}
		if len(hits) == 0 {
			return nil
		}
		if part > 0 {
			// "Title (2)": that part, when the episodes are told apart
			// by part; when they aren't, the title alone has to do.
			var p []cand
			for _, h := range hits {
				if h.part == part {
					p = append(p, h)
				}
			}
			if len(p) == 1 {
				return []store.Episode{p[0].e}
			}
			if len(hits) == 1 && hits[0].part == 0 {
				return []store.Episode{hits[0].e}
			}
			return nil
		}
		if len(hits) == 1 {
			return []store.Episode{hits[0].e}
		}
		// One video for a story's every part (a double-length pilot on
		// DVD, say): all of them, when they're one season's, one after
		// another.
		var out []store.Episode
		for i, h := range hits {
			if h.part == 0 || h.e.Season != hits[0].e.Season || i > 0 && h.e.Number != out[i-1].Number+1 {
				return nil
			}
			out = append(out, h.e)
		}
		return out
	}
	if hits := pick(func(t string) bool { return t == want }); hits != nil {
		return hits
	}
	return pick(func(t string) bool { return strings.HasSuffix(" "+want, " "+t) })
}

// target is the episode (or episodes) a video is for, by season and
// number in the episode order the show's releases use.
type target struct {
	season  int
	numbers []int
}

// nameTarget works out a video's episode from its name and folder in a
// pack that names neither with S01E02: by the episode's title first, as
// DVD and aired orders can differ, and failing that by its place in the
// season, when the season is known and the name has no other title.
func nameTarget(rel string, eps []store.Episode, lo, hi int) (target, bool) {
	season := folderSeason(rel)
	if season == 0 && lo > 0 && lo == hi {
		season = lo
	}
	cands := slices.DeleteFunc(slices.Clone(eps), func(e store.Episode) bool {
		switch {
		case season > 0:
			return e.Season != season
		case lo > 0:
			return e.Season < lo || e.Season > hi
		}
		return false
	})
	if len(cands) == 0 {
		return target{}, false
	}
	base := filepath.Base(rel)
	base = strings.TrimSuffix(base, filepath.Ext(base))
	num, title := 0, base
	if m := reLeadNumber.FindStringSubmatch(base); m != nil {
		num, _ = strconv.Atoi(m[1])
		title = m[2]
	} else if m := reEpTag.FindStringSubmatch(base); m != nil {
		num, _ = strconv.Atoi(m[1])
		title = ""
	}
	if title != "" {
		if hits := byTitle(title, cands); len(hits) > 0 {
			t := target{season: hits[0].Season}
			for _, h := range hits {
				t.numbers = append(t.numbers, h.Number)
			}
			return t, true
		}
	}
	if season == 0 || num == 0 {
		return target{}, false
	}
	if num >= 100 && num/100 == season {
		num %= 100
	}
	i := slices.IndexFunc(cands, func(e store.Episode) bool { return e.Number == num })
	if i < 0 {
		return target{}, false
	}
	if title != "" && normalTitle(title) != "" {
		// The name says a title that isn't this episode's: its place may
		// be counted another way, so it's left to the tags or to you.
		e := cands[i]
		if t, _ := splitPart(e.Title); !sharesWord(title, t) {
			return target{}, false
		}
	}
	return target{season, []int{num}}, true
}

func sharesWord(a, b string) bool {
	wb := words(b)
	return slices.ContainsFunc(words(a), func(w string) bool { return slices.Contains(wb, w) })
}

// toldEpisodes is the episode (or episodes) a video's title tag names
// outright: "Show (S04E03) The Visitor". When the tag also gives the
// episode's title, the title wins over the number, as a release's
// numbering can differ from TMDB's (a double-length premiere counted as
// two episodes on DVD and one on TMDB shifts the rest of the season), and
// a title naming a story's every part goes in as all of them.
func toldEpisodes(title string, eps []store.Episode) (int, []int) {
	s, n := episodeNumbers(title)
	if len(n) == 0 {
		return 0, nil
	}
	loc := reEpisode.FindStringIndex(title)
	rest := strings.TrimSpace(strings.TrimLeft(title[loc[1]:], " ._-)]:"))
	if normalTitle(rest) != "" {
		season := slices.DeleteFunc(slices.Clone(eps), func(e store.Episode) bool { return e.Season != s })
		if hits := byTitle(rest, season); len(hits) > 0 {
			var out []int
			for _, h := range hits {
				out = append(out, h.Number)
			}
			return s, out
		}
	}
	return s, n
}
