package main

import (
	"testing"
	"time"
)

func ebookOnlyItem(seq, title string) absItem {
	var it absItem
	it.Media.Metadata.Title = title
	it.Media.Metadata.AuthorName = "Aleron Kong"
	it.Media.Metadata.Series = &struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Sequence string `json:"sequence"`
	}{ID: "s1", Name: "Chaos Seeds", Sequence: seq}
	it.Media.EbookFormat = "epub"
	it.Media.NumAudioFiles = 0
	return it
}

func audioItem(seq, title string) absItem {
	it := ebookOnlyItem(seq, title)
	it.Media.NumAudioFiles = 1
	it.Media.NumTracks = 1
	return it
}

func product(seq, title, asin string) audibleProduct {
	return audibleProduct{
		ASIN:    asin,
		Title:   title,
		Authors: []audibleName{{Name: "Aleron Kong"}},
		Series:  []audibleSeries{{Title: "Chaos Seeds", Sequence: seq}},
	}
}

// An item that only carries an ebook must not count as owning the audio, and the
// volume must still show up as a missing audiobook.
func TestEbookOnlyVolumeStillMissing(t *testing.T) {
	items := []absItem{ebookOnlyItem("1", "The Land: Founding")}
	owned := ownedFromItems(items, "s1")

	if owned.sequences[1] {
		t.Fatal("ebook-only item counted as owned audio")
	}
	if !owned.ebookOnly[1] {
		t.Fatal("ebook-only item not classified as ebook-only")
	}

	p := buildPayload("s1", "Chaos Seeds", "lib1", owned,
		[]audibleProduct{product("1", "The Land: Founding", "B000000001")}, time.Now())

	if len(p.Missing) != 1 {
		t.Fatalf("expected 1 missing volume, got %d", len(p.Missing))
	}
	if !p.Missing[0].EbookOnly {
		t.Fatal("missing audiobook not flagged as ebook-only")
	}
}

// A normal audiobook still suppresses the gap card.
func TestAudioVolumeIsOwned(t *testing.T) {
	items := []absItem{audioItem("1", "The Land: Founding")}
	owned := ownedFromItems(items, "s1")

	if !owned.sequences[1] {
		t.Fatal("audiobook not counted as owned")
	}

	p := buildPayload("s1", "Chaos Seeds", "lib1", owned,
		[]audibleProduct{product("1", "The Land: Founding", "B000000001")}, time.Now())

	if len(p.Missing) != 0 {
		t.Fatalf("expected no missing volumes, got %d", len(p.Missing))
	}
}

func TestItemHasAudio(t *testing.T) {
	cases := []struct {
		media map[string]any
		want  bool
	}{
		{map[string]any{"numAudioFiles": float64(3)}, true},
		{map[string]any{"numTracks": float64(1)}, true},
		{map[string]any{"numAudioFiles": float64(0), "numTracks": float64(0)}, false},
		{map[string]any{}, false},
	}
	for i, c := range cases {
		it := map[string]any{"media": c.media}
		if got := itemHasAudio(it); got != c.want {
			t.Fatalf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}
