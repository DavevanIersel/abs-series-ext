package main

import "testing"

func TestPreserveGapsKeepsVolumeTheLookupMissed(t *testing.T) {
	prev := &Payload{
		Status: "ok",
		Missing: []Book{
			{ASIN: "B07424XXN2", Sequence: "3"},
			{ASIN: "B078NZ6PFP", Sequence: "6"},
		},
	}
	next := &Payload{
		Status:     "ok",
		FetchedAt:  111,
		OwnedCount: 4,
		Owned: []OwnedBook{
			{Sequence: "1"}, {Sequence: "2"}, {Sequence: "5"}, {Sequence: "8"},
		},
		Missing: []Book{{ASIN: "B074V9MCRJ", Sequence: "4"}},
	}

	got := preserveGaps(prev, next)
	asins := map[string]bool{}
	for _, b := range got.Missing {
		asins[b.ASIN] = true
	}
	if !asins["B074V9MCRJ"] {
		t.Error("the fresh volume must stay")
	}
	if !asins["B07424XXN2"] || !asins["B078NZ6PFP"] {
		t.Errorf("volumes from the previous check must survive a partial lookup, got %v", asins)
	}
	if len(got.Missing) != 3 {
		t.Errorf("missing = %d, want 3", len(got.Missing))
	}
	// reinserted in sequence order
	if got.Missing[0].ASIN != "B07424XXN2" || got.Missing[1].ASIN != "B074V9MCRJ" || got.Missing[2].ASIN != "B078NZ6PFP" {
		t.Errorf("not sorted by sequence: %v", got.Missing)
	}
	if got.AudibleCount != 4+3 {
		t.Errorf("audibleCount = %d, want 7", got.AudibleCount)
	}
}

func TestPreserveGapsDropsNowOwnedVolume(t *testing.T) {
	prev := &Payload{Status: "ok", Missing: []Book{{ASIN: "B0HSK7KQB8", Sequence: "7"}}}
	next := &Payload{
		Status:     "ok",
		OwnedCount: 7,
		Owned:      []OwnedBook{{Sequence: "1"}, {Sequence: "7"}},
	}
	got := preserveGaps(prev, next)
	if len(got.Missing) != 0 {
		t.Errorf("a volume that is owned now must not be re-added: %+v", got.Missing)
	}
}

func TestPreserveGapsKeepsPreviousOnUnmatched(t *testing.T) {
	prev := &Payload{
		Status:    "ok",
		Missing:   []Book{{ASIN: "B0HSK7KQB8", Sequence: "7"}},
		Upcoming:  []Book{{ASIN: "B0FUTURE01", Sequence: "8", ReleaseDate: "2999-01-01"}},
		FetchedAt: 10,
	}
	next := &Payload{Status: "unmatched", FetchedAt: 20}
	got := preserveGaps(prev, next)
	if got.Status != "ok" {
		t.Fatalf("status = %q, want the previous ok payload", got.Status)
	}
	if len(got.Missing) != 1 || len(got.Upcoming) != 1 {
		t.Errorf("gaps lost on unmatched: %+v / %+v", got.Missing, got.Upcoming)
	}
	if got.FetchedAt != 20 {
		t.Errorf("fetchedAt = %d, want the new time so we do not re-check on every page", got.FetchedAt)
	}
	if prev.FetchedAt != 10 {
		t.Error("the previous payload must not be mutated")
	}
}

func TestPreserveGapsNothingToDo(t *testing.T) {
	next := &Payload{Status: "ok", Missing: []Book{{ASIN: "A1", Sequence: "1"}}}
	if got := preserveGaps(nil, next); got != next {
		t.Error("without a previous payload the fresh one is returned as is")
	}
	empty := &Payload{Status: "ok"}
	if got := preserveGaps(empty, next); got != next {
		t.Error("a previous payload without gaps changes nothing")
	}
}

func TestPreservedUpcomingStaysUpcoming(t *testing.T) {
	prev := &Payload{
		Status:   "ok",
		Upcoming: []Book{{ASIN: "B0FUTURE01", Sequence: "9", ReleaseDate: "2999-01-01"}},
	}
	next := &Payload{Status: "ok", OwnedCount: 8}
	got := preserveGaps(prev, next)
	if len(got.Upcoming) != 1 || got.Upcoming[0].ASIN != "B0FUTURE01" {
		t.Errorf("future volume must stay upcoming, got %+v", got.Upcoming)
	}
	if len(got.Missing) != 0 {
		t.Errorf("future volume must not become missing, got %+v", got.Missing)
	}
}
