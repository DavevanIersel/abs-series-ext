package main

import "testing"

func TestSeriesInTitle(t *testing.T) {
	cases := []struct {
		series, title string
		want          bool
	}{
		{"Defiance of the Fall", "Defiance of the Fall 7", true},
		{"Defiance of the Fall", "defiance of the fall 7: a novel", true},
		{"Chaos Seeds", "The Land: Alliances: A LitRPG Saga", false},
		{"The Land", "The Land: Alliances", true},
		{"Spellmonger", "Spellmonger", true},
		{"Tower", "The Tower of Fools", true},
		{"", "Anything", false},
		{"Red Rising", "Morning Star", false},
	}
	for _, c := range cases {
		if got := seriesInTitle(c.series, c.title); got != c.want {
			t.Errorf("seriesInTitle(%q, %q) = %v, want %v", c.series, c.title, got, c.want)
		}
	}
}

func TestSeriesLine(t *testing.T) {
	cases := []struct {
		name string
		n    Notification
		want string
	}{
		{
			name: "series already in the title is dropped",
			n:    Notification{SeriesName: "Defiance of the Fall", Title: "Defiance of the Fall 7", SeqLabel: "7"},
			want: "",
		},
		{
			name: "series shown when the title does not name it",
			n:    Notification{SeriesName: "Chaos Seeds", Title: "The Land: Alliances", SeqLabel: "3"},
			want: "Chaos Seeds #3",
		},
		{
			name: "no sequence number",
			n:    Notification{SeriesName: "Spellmonger", Title: "Hedgewitch"},
			want: "Spellmonger",
		},
		{
			name: "series name present but sequence missing from the title",
			n:    Notification{SeriesName: "Tower", Title: "Tower", SeqLabel: "4"},
			want: "#4",
		},
		{
			name: "nothing to show",
			n:    Notification{Title: "Standalone"},
			want: "",
		},
	}
	for _, c := range cases {
		if got := seriesLine(c.n); got != c.want {
			t.Errorf("%s: seriesLine = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestDisplayTitle(t *testing.T) {
	cases := []struct {
		name string
		n    Notification
		want string
	}{
		{"own title wins", Notification{Title: "The Land: Alliances", SeriesName: "Chaos Seeds", SeqLabel: "3"}, "The Land: Alliances"},
		{"number-only title falls back to series", Notification{Title: "Book 7", SeriesName: "Chaos Seeds", SeqLabel: "7"}, "Chaos Seeds #7"},
		{"hash number title", Notification{Title: "#12", SeriesName: "He Who Fights with Monsters", SeqLabel: "12"}, "He Who Fights with Monsters #12"},
		{"empty title", Notification{Title: "", SeriesName: "Tower", SeqLabel: "2"}, "Tower #2"},
		{"number in the real title is left alone", Notification{Title: "The 7 Deaths of Evelyn Hardcastle", SeriesName: "X", SeqLabel: "1"}, "The 7 Deaths of Evelyn Hardcastle"},
	}
	for _, c := range cases {
		if got := displayTitle(c.n); got != c.want {
			t.Errorf("%s: displayTitle = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestHumanDate(t *testing.T) {
	if got := humanDate("2022-10-26"); got != "26 Oct 2022" {
		t.Errorf("humanDate = %q", got)
	}
	if got := humanDate("2022-01-02"); got != "2 Jan 2022" {
		t.Errorf("humanDate dropped the day: %q", got)
	}
	if got := humanDate(""); got != "" {
		t.Errorf("humanDate empty = %q", got)
	}
	if got := humanDate("not a date"); got != "not a date" {
		t.Errorf("humanDate should pass unparseable input through, got %q", got)
	}
}

func TestRuntimeText(t *testing.T) {
	cases := map[int]string{
		0:    "",
		-5:   "",
		45:   "45m",
		60:   "1h",
		1092: "18h 12m",
		225:  "3h 45m",
	}
	for in, want := range cases {
		if got := runtimeText(in); got != want {
			t.Errorf("runtimeText(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestFactLine(t *testing.T) {
	cases := []struct {
		name string
		n    Notification
		want string
	}{
		{
			name: "new release with runtime",
			n:    Notification{Kind: "new_release", ReleaseDate: "2022-10-26", RuntimeMin: 1092},
			want: "Released 26 Oct 2022 · 18h 12m",
		},
		{
			name: "new release without runtime",
			n:    Notification{Kind: "new_release", ReleaseDate: "2022-10-26"},
			want: "Released 26 Oct 2022",
		},
		{
			name: "date change shows both dates and the shift",
			n:    Notification{Kind: "date_change", Detail: "2027-03-04", ReleaseDate: "2027-06-11"},
			want: "4 Mar 2027 → 11 Jun 2027 (+99 days)",
		},
		{
			name: "release day",
			n:    Notification{Kind: "release_day", ReleaseDate: "2025-05-01", RuntimeMin: 600},
			want: "Out today · 10h",
		},
	}
	for _, c := range cases {
		if got := factLine(c.n); got != c.want {
			t.Errorf("%s: factLine = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestKindMeta(t *testing.T) {
	if _, prio := kindMeta("new_upcoming"); prio != 2 {
		t.Errorf("new_upcoming should be quiet, got priority %d", prio)
	}
	if _, prio := kindMeta("release_day"); prio != 4 {
		t.Errorf("release_day should pop over, got priority %d", prio)
	}
	if tags, _ := kindMeta("new_release"); len(tags) != 2 {
		t.Errorf("new_release should carry two emoji, got %v", tags)
	}
}

func TestComposeMessageSingle(t *testing.T) {
	s := &Server{cfg: Config{AbsPublicURL: "https://abs.example/audiobookshelf", NotifyIconURL: "https://abs.example/icon.png"}}
	msg := s.composeMessage([]Notification{{
		Kind:        "new_release",
		ASIN:        "B07424XXN2",
		SeriesName:  "Chaos Seeds",
		Title:       "The Land: Alliances",
		SeqLabel:    "3",
		ReleaseDate: "2017-07-10",
		RuntimeMin:  580,
		ImageURL:    "https://m.media-amazon.com/images/I/cover.jpg",
		LibraryID:   "lib-1",
		SeriesID:    "ser-1",
	}})
	if msg.Title != "The Land: Alliances" {
		t.Errorf("title = %q", msg.Title)
	}
	if msg.Message != "**Chaos Seeds #3**\nReleased 10 Jul 2017 · 9h 40m" {
		t.Errorf("message = %q", msg.Message)
	}
	if msg.Attach != "https://m.media-amazon.com/images/I/cover.jpg" {
		t.Errorf("cover not attached: %q", msg.Attach)
	}
	if !msg.Markdown {
		t.Error("markdown should be on so the series line is bold")
	}
	if len(msg.Actions) != 2 {
		t.Fatalf("want Audible + Audiobookshelf buttons, got %d", len(msg.Actions))
	}
	if want := "https://abs.example/audiobookshelf/library/lib-1/series/ser-1"; msg.Actions[1].URL != want {
		t.Errorf("Audiobookshelf button = %q, want %q", msg.Actions[1].URL, want)
	}
	if msg.Click == "" {
		t.Error("tapping should open Audible")
	}
}

func TestComposeMessageNoAbsURLOmitsButton(t *testing.T) {
	s := &Server{cfg: Config{}}
	msg := s.composeMessage([]Notification{{Kind: "new_release", ASIN: "B07424XXN2", Title: "X", SeriesName: "S", SeqLabel: "1"}})
	if len(msg.Actions) != 1 || msg.Actions[0].Label != "Audible" {
		t.Errorf("without ABS_PUBLIC_URL only Audible should remain, got %+v", msg.Actions)
	}
}

func TestComposeBatch(t *testing.T) {
	s := &Server{cfg: Config{}}
	items := []Notification{
		{Kind: "new_release", ASIN: "A1", SeriesName: "Defiance of the Fall", Title: "Defiance of the Fall 7", SeqLabel: "7", ReleaseDate: "2022-10-26"},
		{Kind: "new_release", ASIN: "A2", SeriesName: "Defiance of the Fall", Title: "Defiance of the Fall 8", SeqLabel: "8", ReleaseDate: "2022-12-30"},
		{Kind: "new_release", ASIN: "A3", SeriesName: "Defiance of the Fall", Title: "Defiance of the Fall 9", SeqLabel: "9", ReleaseDate: "2023-04-26"},
	}
	msg := s.composeMessage(items)
	if msg.Title != "3 new volumes in Defiance of the Fall" {
		t.Errorf("title = %q", msg.Title)
	}
	if msg.Message != "#7 · #8 · #9\n26 Oct 2022 → 26 Apr 2023" {
		t.Errorf("message = %q", msg.Message)
	}
}
