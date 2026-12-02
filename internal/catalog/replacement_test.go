package catalog

import (
	"encoding/json"
	"testing"
	"time"
)

func fwRepCatalog(t *testing.T) Catalog {
	t.Helper()
	c := New()
	fwRepMustPut(t, c.PutAlias(Alias{Code: "dock-n", Stop: "north", From: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}))
	fwRepMustPut(t, c.PutAlias(Alias{Code: "dock-x", Stop: "junction", From: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)}))
	fwRepMustPut(t, c.PutRun(Run{
		ID: "OLD-1", Route: "R1", Carrier: "alder", Vehicle: "V-OLD",
		Start: time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC),
		End:   time.Date(2026, 1, 15, 1, 0, 0, 0, time.UTC),
		Stops: []string{"north", "junction"},
	}))
	fwRepMustPut(t, c.PutRun(Run{
		ID: "NEW-1", Route: "R1", Carrier: "birch", Vehicle: "V-NEW1",
		Start: time.Date(2026, 1, 15, 0, 5, 0, 0, time.UTC),
		End:   time.Date(2026, 1, 15, 1, 5, 0, 0, time.UTC),
		Stops: []string{"north", "junction"},
	}))
	fwRepMustPut(t, c.PutRun(Run{
		ID: "NEW-2", Route: "R2", Carrier: "cedar", Vehicle: "V-NEW2",
		Start: time.Date(2026, 1, 15, 0, 10, 0, 0, time.UTC),
		End:   time.Date(2026, 1, 15, 1, 10, 0, 0, time.UTC),
		Stops: []string{"north", "junction"},
	}))
	fwRepMustPut(t, c.PutCancellation(Cancellation{RunID: "OLD-1", At: time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC)}))
	return c
}

func fwRepMustPut(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("publish failed: %v", err)
	}
}

func window() (time.Time, time.Time) {
	return time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 1, 15, 2, 0, 0, 0, time.UTC)
}

func TestFWRepResolveSingleMatch(t *testing.T) {
	c := fwRepCatalog(t)
	from, to := window()
	fwRepMustPut(t, c.PutReplacement(Replacement{
		ID: "RC-1", OldRunID: "OLD-1", NewRunID: "NEW-1", Vehicle: "V-NEW1", From: from, To: to,
	}))
	at := time.Date(2026, 1, 15, 0, 20, 0, 0, time.UTC)
	d := c.ResolveReplacement("OLD-1", at, "card-1", "tap-1")
	if d.Status != ReplacementResolved || d.Run.ID != "NEW-1" || d.Credential.ID != "RC-1" {
		t.Fatalf("unexpected decision: %+v", d)
	}
}

func TestFWRepResolveWindowBoundaries(t *testing.T) {
	c := fwRepCatalog(t)
	from, to := window()
	fwRepMustPut(t, c.PutReplacement(Replacement{
		ID: "RC-1", OldRunID: "OLD-1", NewRunID: "NEW-1", From: from, To: to,
	}))
	cases := []struct {
		name string
		at   time.Time
		want string
	}{
		{"before window", from.Add(-time.Second), ReplacementMissing},
		{"at from inclusive", from, ReplacementResolved},
		{"inside", from.Add(30 * time.Minute), ReplacementResolved},
		{"at to inclusive", to, ReplacementResolved},
		{"after window", to.Add(time.Second), ReplacementMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := c.ResolveReplacement("OLD-1", tc.at, "card-1", "tap-1")
			if d.Status != tc.want {
				t.Fatalf("status = %q, want %q (candidates %+v)", d.Status, tc.want, d.Candidates)
			}
		})
	}
}

func TestFWRepResolveMissing(t *testing.T) {
	c := fwRepCatalog(t)
	d := c.ResolveReplacement("OLD-1", time.Date(2026, 1, 15, 0, 20, 0, 0, time.UTC), "card-1", "tap-1")
	if d.Status != ReplacementMissing || len(d.Candidates) != 0 {
		t.Fatalf("want missing with no candidates, got %+v", d)
	}
}

func TestFWRepResolveAmbiguous(t *testing.T) {
	c := fwRepCatalog(t)
	from, to := window()
	fwRepMustPut(t, c.PutReplacement(Replacement{ID: "RC-1", OldRunID: "OLD-1", NewRunID: "NEW-1", From: from, To: to}))
	fwRepMustPut(t, c.PutReplacement(Replacement{ID: "RC-2", OldRunID: "OLD-1", NewRunID: "NEW-2", From: from, To: to}))
	at := time.Date(2026, 1, 15, 0, 20, 0, 0, time.UTC)
	d := c.ResolveReplacement("OLD-1", at, "card-1", "tap-1")
	if d.Status != ReplacementAmbiguous {
		t.Fatalf("want ambiguous, got %q", d.Status)
	}
	if len(d.Candidates) != 2 {
		t.Fatalf("want two candidates, got %+v", d.Candidates)
	}
	if d.Candidates[0].RunID != "NEW-1" || d.Candidates[1].RunID != "NEW-2" {
		t.Fatalf("candidates not sorted by run id: %+v", d.Candidates)
	}
}

func TestFWRepResolveScope(t *testing.T) {
	c := fwRepCatalog(t)
	from, to := window()
	fwRepMustPut(t, c.PutReplacement(Replacement{
		ID: "RC-CARD", OldRunID: "OLD-1", NewRunID: "NEW-1", Card: "card-9", From: from, To: to,
	}))
	fwRepMustPut(t, c.PutReplacement(Replacement{
		ID: "RC-TAP", OldRunID: "OLD-1", NewRunID: "NEW-2", TapID: "tap-7", From: from, To: to,
	}))
	at := from.Add(20 * time.Minute)

	if d := c.ResolveReplacement("OLD-1", at, "card-1", "tap-1"); d.Status != ReplacementMissing {
		t.Fatalf("unscoped tap should miss scoped credentials, got %q", d.Status)
	}
	if d := c.ResolveReplacement("OLD-1", at, "card-9", "tap-1"); d.Status != ReplacementResolved || d.Run.ID != "NEW-1" {
		t.Fatalf("card-scoped match failed: %+v", d)
	}
	if d := c.ResolveReplacement("OLD-1", at, "card-1", "tap-7"); d.Status != ReplacementResolved || d.Run.ID != "NEW-2" {
		t.Fatalf("tap-scoped match failed: %+v", d)
	}
	// The same tap matching both scoped credentials points at two runs.
	d := c.ResolveReplacement("OLD-1", at, "card-9", "tap-7")
	if d.Status != ReplacementAmbiguous {
		t.Fatalf("overlapping scoped matches should be ambiguous, got %q", d.Status)
	}
}

func TestFWRepResolveVehicleOnly(t *testing.T) {
	c := fwRepCatalog(t)
	from, to := window()
	fwRepMustPut(t, c.PutReplacement(Replacement{
		ID: "RC-V", OldRunID: "OLD-1", Vehicle: "V-NEW1", From: from, To: to,
	}))
	d := c.ResolveReplacement("OLD-1", from.Add(20*time.Minute), "card-1", "tap-1")
	if d.Status != ReplacementResolved || d.Run.ID != "NEW-1" {
		t.Fatalf("vehicle-only resolution failed: %+v", d)
	}
}

func TestFWRepJSONAliases(t *testing.T) {
	payload := `{
		"id": "RC-9",
		"cancelled_run_id": "OLD-1",
		"replacement_run_id": "NEW-1",
		"replacement_vehicle": "V-NEW1",
		"card_id": "card-1",
		"effective_from": "2026-01-15T08:00:00+08:00",
		"effective_to": "2026-01-15T10:00:00+08:00"
	}`
	var r Replacement
	if err := json.Unmarshal([]byte(payload), &r); err != nil {
		t.Fatal(err)
	}
	if r.ID != "RC-9" || r.OldRunID != "OLD-1" || r.NewRunID != "NEW-1" ||
		r.Vehicle != "V-NEW1" || r.Card != "card-1" {
		t.Fatalf("alias decoding incomplete: %+v", r)
	}
	if want := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC); !r.From.Equal(want) {
		t.Fatalf("from = %v, want %v", r.From, want)
	}
	out, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var echoed map[string]any
	if err := json.Unmarshal(out, &echoed); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"old_run_id", "new_run_id", "cancelled_run_id", "replacement_run_id", "effective_from"} {
		if _, ok := echoed[key]; !ok {
			t.Errorf("marshaled JSON missing alias key %q: %s", key, out)
		}
	}
}

func TestFWRepPutWindowValidation(t *testing.T) {
	c := New()
	now := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	bad := Replacement{ID: "x", OldRunID: "o", NewRunID: "n", From: now, To: now}
	if err := c.PutReplacement(bad); err == nil {
		t.Fatal("expected window validation error for equal window ends")
	}
	if err := c.PutReplacement(Replacement{ID: "x", OldRunID: "o", NewRunID: "n", From: now.Add(time.Hour), To: now}); err == nil {
		t.Fatal("expected window validation error for inverted window")
	}
}
