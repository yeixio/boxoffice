// Package quality names the kinds of copy Box Office can want for a movie
// or episode, ranked from worst to best, and the profiles that say which of
// them a title takes and when to stop upgrading.
package quality

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Quality is one kind of copy, such as a 1080p web download.
type Quality struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Source     string `json:"source"`     // tv, web, webrip, dvd, bluray, remux, a pre-release source, unknown
	Resolution int    `json:"resolution"` // vertical lines; 0 when unknown or beside the point
	// PreRelease is a copy made before the film came out for people to
	// watch at home: filmed in a cinema, or a screener sent out for awards.
	// Each ranks below every real copy, so a profile that takes one still
	// looks for the real copy once it's out.
	PreRelease bool `json:"preRelease,omitempty"`
}

// All lists every quality from worst to best. IDs never change: profiles
// store them. New ones get new IDs wherever they rank.
var All = []Quality{
	{0, "Unknown", "unknown", 0, false},
	{18, "Cam", "cam", 0, true},
	{19, "Telesync", "telesync", 0, true},
	{20, "Telecine", "telecine", 0, true},
	{21, "Workprint", "workprint", 0, true},
	{22, "Regional", "regional", 480, true},
	{23, "Screener SD", "screener", 480, true},
	{24, "Screener HD", "screener", 1080, true},
	{1, "SDTV", "tv", 480, false},
	{2, "DVD", "dvd", 480, false},
	{3, "WEB 480p", "web", 480, false},
	{4, "HDTV 720p", "tv", 720, false},
	{5, "WEBRip 720p", "webrip", 720, false},
	{6, "WEB 720p", "web", 720, false},
	{7, "Blu-ray 720p", "bluray", 720, false},
	{8, "HDTV 1080p", "tv", 1080, false},
	{9, "WEBRip 1080p", "webrip", 1080, false},
	{10, "WEB 1080p", "web", 1080, false},
	{11, "Blu-ray 1080p", "bluray", 1080, false},
	{12, "Remux 1080p", "remux", 1080, false},
	{13, "HDTV 2160p", "tv", 2160, false},
	{14, "WEBRip 2160p", "webrip", 2160, false},
	{15, "WEB 2160p", "web", 2160, false},
	{16, "Blu-ray 2160p", "bluray", 2160, false},
	{17, "Remux 2160p", "remux", 2160, false},
}

// ByID finds a quality.
func ByID(id int) (Quality, bool) {
	i := slices.IndexFunc(All, func(q Quality) bool { return q.ID == id })
	if i < 0 {
		return Quality{}, false
	}
	return All[i], true
}

// Rank orders qualities: higher is better.
func Rank(id int) int {
	return slices.IndexFunc(All, func(q Quality) bool { return q.ID == id })
}

// Profile says which qualities a title takes and the one at which Box
// Office stops looking for a better copy.
type Profile struct {
	ID        int    `json:"id"`
	Name      string `json:"name"`
	Allowed   []int  `json:"allowed"` // quality IDs
	Cutoff    int    `json:"cutoff"`  // a quality ID in Allowed
	UpgradeOK bool   `json:"upgrade"` // keep looking for better copies until the cutoff
	// Locked is the Do not touch profile: Box Office never searches for,
	// grabs, replaces, moves or deletes the files of a title on it.
	Locked bool `json:"locked"`
	// Sizes are how big a copy may be for its running time.
	Sizes Sizes `json:"sizes"`
	// Prefs are words and release groups to prefer, avoid or never take.
	Prefs Prefs `json:"prefs"`
}

// DoNotTouchName is the name of the Do not touch profile.
const DoNotTouchName = "Do not touch"

// DoNotTouch is the profile for media Box Office must leave as it is.
func DoNotTouch() Profile {
	var all []int
	for _, q := range All {
		all = append(all, q.ID)
	}
	slices.Sort(all)
	return Profile{Name: DoNotTouchName, Allowed: all, Cutoff: 0, Locked: true}
}

// Check says what's wrong with a profile, if anything.
func (p Profile) Check() error {
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("give the profile a name")
	}
	if len(p.Allowed) == 0 {
		return errors.New("pick at least one quality")
	}
	for _, id := range p.Allowed {
		if _, ok := ByID(id); !ok {
			return fmt.Errorf("there's no quality %d", id)
		}
	}
	if !slices.Contains(p.Allowed, p.Cutoff) {
		return errors.New("the cutoff has to be one of the qualities the profile takes")
	}
	if err := p.Sizes.check(); err != nil {
		return err
	}
	return p.Prefs.check()
}

// Accepts says whether a copy of quality q is one the profile takes. Do
// not touch takes none.
func (p Profile) Accepts(q int) bool { return !p.Locked && slices.Contains(p.Allowed, q) }

// Wants says whether a title whose best copy has quality have (or no copy,
// when has is false) still wants a copy of quality q.
func (p Profile) Wants(has bool, have, q int) bool {
	if !p.Accepts(q) {
		return false
	}
	if !has {
		return true
	}
	if !p.CutoffUnmet(have) {
		return false
	}
	return Rank(q) > Rank(have)
}

// CutoffUnmet says whether a copy of quality have is one the profile
// still looks to upgrade: upgrades are on and it's below the cutoff.
func (p Profile) CutoffUnmet(have int) bool {
	return !p.Locked && p.UpgradeOK && Rank(have) < Rank(p.Cutoff)
}

// Defaults are the profiles a new server starts with.
func Defaults() []Profile {
	return []Profile{
		{Name: "Any", Allowed: ids(1, 17), Cutoff: 10, UpgradeOK: true},
		{Name: "HD 1080p", Allowed: []int{8, 9, 10, 11, 12}, Cutoff: 10, UpgradeOK: true},
		{Name: "Ultra HD 4K", Allowed: []int{13, 14, 15, 16, 17}, Cutoff: 15, UpgradeOK: true},
	}
}

func ids(from, to int) []int {
	var out []int
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}

var (
	reRes    = regexp.MustCompile(`(?i)\b(2160|1080|720|576|480)[pi]\b|\b(4k|uhd)\b`)
	reRemux  = regexp.MustCompile(`(?i)\bremux\b`)
	reBluray = regexp.MustCompile(`(?i)\b(blu-?ray|bdrip|brrip|bd(25|50)?)\b`)
	reWebRip = regexp.MustCompile(`(?i)\bweb-?rip\b`)
	reWeb    = regexp.MustCompile(`(?i)\bweb(-?dl)?\b|\b(amzn|nf|dsnp|hmax|atvp|hulu)\b`)
	reHDTV   = regexp.MustCompile(`(?i)\b(hdtv|pdtv|sdtv|tvrip)\b`)
	reDVD    = regexp.MustCompile(`(?i)\b(dvd(rip|r|5|9)?)\b`)
	// Upscaled releases ("1080p AI Upscale DVD") are made bigger than their
	// source by software, and named for both sizes.
	reUpscale = regexp.MustCompile(`(?i)\b(ai[ -]?)?up-?scaled?\b`)
)

// Parse guesses a release's or file's quality from its name.
func Parse(name string) Quality {
	if q, ok := preRelease(name); ok {
		return q
	}
	name = strings.NewReplacer(".", " ", "_", " ").Replace(name)
	res := resolutionOf(name)
	source := sourceOf(name)
	if source == "" && res == 0 {
		return All[0]
	}
	if source == "" {
		source = "web" // the commonest source today, when a name only gives the size
	}
	if res == 0 {
		res = map[string]int{"dvd": 480, "tv": 480, "web": 1080, "webrip": 1080, "bluray": 1080, "remux": 1080}[source]
	}
	if source == "remux" && res < 1080 {
		res = 1080
	}
	if source == "dvd" {
		// An upscale of a DVD to 720p or more counts as a WEBRip of that
		// size: re-encoded from another copy, but bigger and sharper than
		// the disc, so it's an upgrade over a DVD or a TV copy.
		if r := resolutionOf(name); r >= 720 && reUpscale.MatchString(name) {
			source, res = "webrip", r
		} else {
			return dvd
		}
	}
	for _, q := range All {
		if q.Source == source && q.Resolution == res {
			return q
		}
	}
	// Combinations the list doesn't have, like 480p Blu-ray, go to the nearest.
	for _, q := range slices.Backward(All) {
		if q.Resolution == res && !q.PreRelease {
			return q
		}
	}
	return All[0]
}

// resolutionOf is the picture size a name gives (480, 720, 1080 or 2160),
// or 0 when it doesn't say.
func resolutionOf(name string) int {
	res := 0
	if m := reRes.FindStringSubmatch(name); m != nil {
		switch {
		case m[2] != "":
			res = 2160
		default:
			fmt.Sscan(m[1], &res)
		}
	}
	if res == 576 {
		res = 480
	}
	return res
}

// SourceOf is where a release's or file's name says the copy came from
// (remux, bluray, webrip, web, tv or dvd), or "" when it doesn't say.
func SourceOf(name string) string {
	return sourceOf(strings.NewReplacer(".", " ", "_", " ").Replace(name))
}

func sourceOf(name string) string {
	switch {
	case reRemux.MatchString(name):
		return "remux"
	case reBluray.MatchString(name):
		return "bluray"
	case reWebRip.MatchString(name):
		return "webrip"
	case reWeb.MatchString(name):
		return "web"
	case reHDTV.MatchString(name):
		return "tv"
	case reDVD.MatchString(name):
		return "dvd"
	}
	return ""
}
