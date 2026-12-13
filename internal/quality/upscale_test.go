package quality

import "testing"

func TestParseUpscale(t *testing.T) {
	for name, want := range map[string]string{
		"Show S01-S07 (1080p AI Upscale DVD x265 HEVC 10bit AAC 5.1 Group)-xpost": "WEBRip 1080p",
		"Show.S03.720p.Upscaled.DVDRip.x264-GRP":                                  "WEBRip 720p",
		"Show.S03.DVDRip.x264-GRP":                                                "DVD",
		"Show.S03.1080p.DVDRip.x264-GRP":                                          "DVD",
		"Show.S03.480p.AI.Upscale.DVD-GRP":                                        "DVD",
	} {
		if got := Parse(name).Name; got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}
