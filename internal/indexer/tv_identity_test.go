package indexer

import (
	"reflect"
	"testing"

	"github.com/datahearth/streamline/ent"
)

func TestTVReleaseIdentity(t *testing.T) {
	show := &ent.TVShow{
		Title: "Avatar: The Last Airbender", Year: 2005, TvdbID: 74852,
		ImdbID: "tt0417299", Aliases: []string{"Avatar: The Legend of Aang"},
	}
	tests := []struct {
		name    string
		release SearchResult
		want    bool
	}{
		{"remake episode", SearchResult{Title: "Avatar The Last Airbender 2024 S01E05 1080p HEVC"}, false},
		{"remake year after episode", SearchResult{Title: "Avatar The Last Airbender S01E05 2024 2160p WEB"}, false},
		{"remake season", SearchResult{Title: "Avatar.The.Last.Airbender.(2024).S01.1080p"}, false},
		{"remake series", SearchResult{Title: "Avatar The Last Airbender (2024) Complete"}, false},
		{"remake alias", SearchResult{Title: "[Group] Avatar The Legend of Aang 2024 S01E05"}, false},
		{"same year", SearchResult{Title: "Avatar The Last Airbender (2005) S01-S03 Complete"}, true},
		{"same year after episode", SearchResult{Title: "Avatar The Last Airbender S01E05 2005 1080p"}, true},
		{"no stated identity", SearchResult{Title: "Avatar The Last Airbender S01E05 The King of Omashu 1080p"}, true},
		{"episode title starts with year", SearchResult{Title: "Avatar The Last Airbender S01E05 2001 A Space Odyssey 1080p"}, true},
		{"date-based episode", SearchResult{Title: "Avatar The Last Airbender 2024.12.20 1080p"}, true},
		{"conflicting TVDB ID", SearchResult{Title: "Avatar The Last Airbender S01E05", TVDBID: 385925}, false},
		{"conflicting IMDb ID", SearchResult{Title: "Avatar The Last Airbender S01E05", IMDbID: 9018736}, false},
		{"matching ID", SearchResult{Title: "Avatar The Last Airbender S01E05", TVDBID: 74852, IMDbID: 417299}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := MatchesTVReleaseIdentity(tc.release, show); got != tc.want {
				t.Fatalf("matches: got %t, want %t", got, tc.want)
			}
		})
	}

	numeric := &ent.TVShow{Title: "Space: 1999", Year: 1975, Aliases: []string{"Space"}}
	if !MatchesTVReleaseIdentity(SearchResult{Title: "Space.1999.S01E01"}, numeric) {
		t.Fatal("number that is part of a known title was treated as the series year")
	}
	if !MatchesTVReleaseIdentity(tests[0].release, &ent.TVShow{Title: show.Title}) {
		t.Fatal("the show has no known year to contradict")
	}

	input := []SearchResult{tests[0].release, tests[7].release, tests[5].release}
	want := []SearchResult{input[1], input[2]}
	original := append([]SearchResult(nil), input...)
	if got := FilterTVReleaseIdentity(input, show); !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered results: got %#v, want %#v", got, want)
	}
	if !reflect.DeepEqual(input, original) {
		t.Fatal("filter mutated the original results")
	}
}
