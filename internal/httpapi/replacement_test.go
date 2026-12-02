package httpapi_test

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"fareweave/internal/catalog"
	"fareweave/internal/clearing"
	"fareweave/internal/events"
	"fareweave/internal/httpapi"
	"fareweave/internal/journey"
)

func fwRepMustJSON(t *testing.T, body any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func fwRepJSONStep(t *testing.T, method, path string, body any) step {
	return step{Method: method, Path: path, Body: fwRepMustJSON(t, body)}
}

func fwRepTapStep(id, card, runID, vehicle, code, at, kind string, paid int64) step {
	raw, err := json.Marshal(map[string]any{
		"id": id, "card": card, "run_id": runID, "vehicle": vehicle,
		"reader": vehicle + "-reader", "code": code, "at": at,
		"kind": kind, "paid_cents": paid,
	})
	if err != nil {
		panic(err)
	}
	return step{Method: http.MethodPost, Path: "/taps", Body: raw}
}

// fwRepFixture publishes the shared alias/run scaffold used by the
// replacement scenarios. Times are expressed in UTC+08:00 so the operating
// day stays 2026-01-15 (after the 04:00 cutoff).
func fwRepFixture(t *testing.T, h http.Handler) {
	t.Helper()
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/aliases", map[string]any{
		"code": "dock-n", "stop": "north", "from": "2025-01-01T00:00:00+08:00",
	}), http.StatusNoContent)
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/aliases", map[string]any{
		"code": "dock-x", "stop": "junction", "from": "2025-01-01T00:00:00+08:00",
	}), http.StatusNoContent)
}

func fwRepPutRun(t *testing.T, h http.Handler, run catalog.Run) {
	t.Helper()
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/runs", run), http.StatusNoContent)
}

func fwRepJanOldRun() catalog.Run {
	return catalog.Run{
		ID: "FEED-01", Route: "F1", Carrier: "alder", Vehicle: "BUS-OLD",
		Start: time.Date(2026, 1, 15, 8, 0, 0, 0, fwRepZone()),
		End:   time.Date(2026, 1, 15, 9, 0, 0, 0, fwRepZone()),
		Stops: []string{"north", "junction"},
	}
}

func fwRepJanNewRun() catalog.Run {
	return catalog.Run{
		ID: "FEED-01-R", Route: "F1", Carrier: "birch", Vehicle: "BUS-NEW",
		Start: time.Date(2026, 1, 15, 8, 5, 0, 0, fwRepZone()),
		End:   time.Date(2026, 1, 15, 9, 5, 0, 0, fwRepZone()),
		Stops: []string{"north", "junction"},
	}
}

func fwRepZone() *time.Location { return time.FixedZone("UTC+08", 8*60*60) }

func fwRepCredential(id, oldRun, newRun, vehicle, from, to string) map[string]any {
	return map[string]any{
		"id": id, "old_run_id": oldRun, "new_run_id": newRun, "vehicle": vehicle,
		"from": from, "to": to,
	}
}

// TestFWRepReattributionAfterClosedCycle is the
// headline rule: a January closure posted the paid leg to the old carrier;
// cancelling the run and proving the replacement after closure makes the open
// February cycle reverse the old carrier and compensate the actual carrier.
func TestFWRepReattributionAfterClosedCycle(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	s := open(t, file)
	h := httpapi.New(s, fixedNow)
	fwRepFixture(t, h)
	fwRepPutRun(t, h, fwRepJanOldRun())

	board := fwRepTapStep("rep-board", "rep-card", "FEED-01", "BUS-OLD", "dock-n",
		"2026-01-15T08:10:00+08:00", "board", 500)
	alight := fwRepTapStep("rep-alight", "rep-card", "FEED-01", "BUS-OLD", "dock-x",
		"2026-01-15T08:50:00+08:00", "alight", 0)
	boardAssignment := parse[events.Assignment](t, request(t, h, board, http.StatusCreated))
	check(t, "original board carrier", boardAssignment.Carrier, "alder")
	check(t, "original board service day", boardAssignment.ServiceDay, "2026-01-15")
	request(t, h, alight, http.StatusCreated)

	jan := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "January target", jan.Totals, clearing.Allocation{"alder": 500})
	request(t, h, step{Method: "POST", Path: "/cycles/2026-01/close"}, http.StatusOK)

	// Cancel the sealed shift and publish the actual replacement plus proof.
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/cancellations", map[string]any{
		"run_id": "FEED-01", "at": "2026-01-16T10:00:00+08:00", "reason": "vehicle breakdown",
	}), http.StatusNoContent)
	fwRepPutRun(t, h, fwRepJanNewRun())
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/replacements",
		fwRepCredential("RC-1", "FEED-01", "FEED-01-R", "BUS-NEW",
			"2026-01-15T07:30:00+08:00", "2026-01-15T09:30:00+08:00")), http.StatusNoContent)

	// Raw record is untouched but the assignment now follows the actual run,
	// with the old run number and carrier still attached.
	gotBoard := parse[events.Assignment](t, request(t, h, step{Method: "GET", Path: "/taps/rep-board"}, http.StatusOK))
	if gotBoard.Issue != "" {
		t.Fatalf("board should resolve, got issue %q: %s", gotBoard.Issue, gotBoard.IssueDetail)
	}
	check(t, "effective carrier", gotBoard.Carrier, "birch")
	check(t, "effective route", gotBoard.Route, "F1")
	check(t, "effective stop", gotBoard.Stop, "north")
	check(t, "effective position", gotBoard.Position, 0)
	check(t, "raw run id preserved", gotBoard.Tap.RunID, "FEED-01")
	check(t, "original run id trace", gotBoard.OriginalRunID, "FEED-01")
	check(t, "original carrier trace", gotBoard.OriginalCarrier, "alder")
	if gotBoard.Replacement == nil {
		t.Fatal("replacement trace missing")
	}
	check(t, "trace credential", gotBoard.Replacement.CredentialID, "RC-1")
	check(t, "trace old run", gotBoard.Replacement.OldRunID, "FEED-01")
	check(t, "trace effective run", gotBoard.Replacement.RunID, "FEED-01-R")
	check(t, "trace effective carrier", gotBoard.Replacement.Carrier, "birch")
	if want := time.Date(2026, 1, 14, 23, 30, 0, 0, time.UTC); !gotBoard.Replacement.From.Equal(want) {
		t.Errorf("trace window from = %v, want %v", gotBoard.Replacement.From, want)
	}

	gotAlight := parse[events.Assignment](t, request(t, h, step{Method: "GET", Path: "/taps/rep-alight"}, http.StatusOK))
	if gotAlight.Issue != "" {
		t.Fatalf("alight should resolve, got issue %q", gotAlight.Issue)
	}
	check(t, "alight effective carrier", gotAlight.Carrier, "birch")
	check(t, "alight position on replacement", gotAlight.Position, 1)
	if gotAlight.Replacement == nil || gotAlight.Replacement.RunID != "FEED-01-R" {
		t.Fatalf("alight replacement trace wrong: %+v", gotAlight.Replacement)
	}

	built := parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/rep-card"}, http.StatusOK))
	if len(built.Journeys) != 1 || len(built.Journeys[0].Legs) != 1 || len(built.Issues) != 0 {
		t.Fatalf("unexpected journey result: %+v", built)
	}
	leg := built.Journeys[0].Legs[0]
	check(t, "re-attributed leg carrier", leg.Board.Carrier, "birch")
	check(t, "leg weight on replacement topology", leg.Weight, 1)
	if leg.Alight == nil || leg.Alight.Carrier != "birch" {
		t.Fatalf("alight leg not re-attributed: %+v", leg.Alight)
	}

	cycles := parse[struct {
		Open     string   `json:"open"`
		Closed   []string `json:"closed"`
		Revision uint64   `json:"revision"`
	}](t, request(t, h, step{Method: "GET", Path: "/cycles"}, http.StatusOK))
	check(t, "open cycle after January close", cycles.Open, "2026-02")
	check(t, "closed cycles", cycles.Closed, []string{"2026-01"})

	// The pending-sealing February cycle carries the reversal + compensation.
	feb := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-02/preview"}, http.StatusOK))
	wantDelta := clearing.Allocation{"alder": -500, "birch": 500}
	check(t, "February delta totals", feb.Totals, wantDelta)
	if len(feb.Postings) != 1 {
		t.Fatalf("expected one adjustment posting, got %+v", feb.Postings)
	}
	p := feb.Postings[0]
	check(t, "adjustment journey", p.JourneyID, "rep-board")
	check(t, "origin cycle stays January", p.OriginCycle, "2026-01")
	check(t, "previously posted", p.PreviouslyPaid, clearing.Allocation{"alder": 500})
	check(t, "new target", p.Target, clearing.Allocation{"birch": 500})
	check(t, "delta", p.Delta, wantDelta)
	if len(feb.Issues) != 0 {
		t.Fatalf("resolved scenario must not list issues: %+v", feb.Issues)
	}
	request(t, h, step{Method: "POST", Path: "/cycles/2026-02/close"}, http.StatusOK)

	recon := parse[clearing.Reconciliation](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-02/reconciliation"}, http.StatusOK))
	check(t, "February activity", recon.Activity, wantDelta)
	check(t, "February opening", recon.Opening, clearing.Allocation{"alder": 500})
	check(t, "February closing", recon.Closing, clearing.Allocation{"birch": 500})
	check(t, "February discrepancy", len(recon.Difference), 0)

	// Closed January receipt is immutable and still shows the old posting.
	h2 := httpapi.New(open(t, file), fixedNow)
	janReceipt := parse[clearing.Snapshot](t, request(t, h2, step{Method: "GET", Path: "/cycles/2026-01"}, http.StatusOK))
	check(t, "frozen January totals", janReceipt.Totals, clearing.Allocation{"alder": 500})

	// March has nothing left to adjust: cumulative postings equal the target.
	mar := parse[clearing.Report](t, request(t, h2, step{Method: "GET", Path: "/cycles/2026-03/preview"}, http.StatusOK))
	check(t, "March postings", len(mar.Postings), 0)

	// Durable catalog facts survived restart.
	state, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := state.Catalog.Cancellations["FEED-01"]; !ok {
		t.Error("cancellation not persisted")
	}
	if rc, ok := state.Catalog.Replacements["RC-1"]; !ok || rc.NewRunID != "FEED-01-R" {
		t.Errorf("replacement not persisted: %+v", state.Catalog.Replacements)
	}
}

// TestFWRepMissingEvidenceHoldThenResolve shows the suspend path and
// that publishing evidence later replays the raw taps into attribution.
func TestFWRepMissingEvidenceHoldThenResolve(t *testing.T) {
	h := httpapi.New(open(t, filepath.Join(t.TempDir(), "state.json")), fixedNow)
	fwRepFixture(t, h)
	fwRepPutRun(t, h, catalog.Run{
		ID: "HOLD-OLD", Route: "H1", Carrier: "alder", Vehicle: "BUS-HOLD",
		Start: time.Date(2026, 1, 20, 8, 0, 0, 0, fwRepZone()),
		End:   time.Date(2026, 1, 20, 9, 0, 0, 0, fwRepZone()),
		Stops: []string{"north", "junction"},
	})
	board := fwRepTapStep("hold-board", "hold-card", "HOLD-OLD", "BUS-HOLD", "dock-n",
		"2026-01-20T08:10:00+08:00", "board", 300)
	alight := fwRepTapStep("hold-alight", "hold-card", "HOLD-OLD", "BUS-HOLD", "dock-x",
		"2026-01-20T08:50:00+08:00", "alight", 0)
	request(t, h, board, http.StatusCreated)
	request(t, h, alight, http.StatusCreated)
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/cancellations", map[string]any{
		"run_id": "HOLD-OLD", "at": "2026-01-20T12:00:00+08:00",
	}), http.StatusNoContent)

	held := parse[events.Assignment](t, request(t, h, step{Method: "GET", Path: "/taps/hold-board"}, http.StatusOK))
	check(t, "missing evidence code", held.Issue, events.IssueReplacementMissing)
	check(t, "held assignment keeps old carrier context", held.Carrier, "alder")
	if len(held.Candidates) != 0 || held.Replacement != nil {
		t.Fatalf("missing-evidence assignment must have no trace/candidates: %+v", held)
	}
	if held.IssueDetail == "" {
		t.Error("hold should carry a human-readable detail")
	}

	built := parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/hold-card"}, http.StatusOK))
	if len(built.Journeys) != 0 {
		t.Fatalf("held taps must not build journeys: %+v", built.Journeys)
	}
	if len(built.Issues) != 2 {
		t.Fatalf("want two held tap issues, got %+v", built.Issues)
	}
	for _, issue := range built.Issues {
		check(t, "hold issue code", issue.Code, events.IssueReplacementMissing)
	}
	preview := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "held cycle totals", preview.Totals, clearing.Allocation{})
	if len(preview.Issues) != 2 {
		t.Fatalf("preview should carry hold issues: %+v", preview.Issues)
	}

	// Evidence arrives: a replacement run and an explicit credential.
	fwRepPutRun(t, h, catalog.Run{
		ID: "HOLD-NEW", Route: "H1", Carrier: "birch", Vehicle: "BUS-HOLD-NEW",
		Start: time.Date(2026, 1, 20, 8, 5, 0, 0, fwRepZone()),
		End:   time.Date(2026, 1, 20, 9, 5, 0, 0, fwRepZone()),
		Stops: []string{"north", "junction"},
	})
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/replacements",
		fwRepCredential("RC-H", "HOLD-OLD", "HOLD-NEW", "BUS-HOLD-NEW",
			"2026-01-20T07:30:00+08:00", "2026-01-20T09:30:00+08:00")), http.StatusNoContent)

	resolved := parse[events.Assignment](t, request(t, h, step{Method: "GET", Path: "/taps/hold-board"}, http.StatusOK))
	if resolved.Issue != "" || resolved.Carrier != "birch" || resolved.Replacement == nil {
		t.Fatalf("tap should resolve after evidence: %+v", resolved)
	}
	built = parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/hold-card"}, http.StatusOK))
	if len(built.Journeys) != 1 || len(built.Issues) != 0 {
		t.Fatalf("after evidence want one clean journey: %+v", built)
	}
	preview = parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "resolved totals", preview.Totals, clearing.Allocation{"birch": 300})
}

// TestFWRepAmbiguousVehiclesAndCorrection covers the
// two-matching-vehicles rule and the correction loop via credential ID.
func TestFWRepAmbiguousVehiclesAndCorrection(t *testing.T) {
	h := httpapi.New(open(t, filepath.Join(t.TempDir(), "state.json")), fixedNow)
	fwRepFixture(t, h)
	fwRepPutRun(t, h, catalog.Run{
		ID: "AMB-OLD", Route: "A1", Carrier: "alder", Vehicle: "BUS-OLD",
		Start: time.Date(2026, 1, 21, 8, 0, 0, 0, fwRepZone()),
		End:   time.Date(2026, 1, 21, 9, 0, 0, 0, fwRepZone()),
		Stops: []string{"north", "junction"},
	})
	request(t, h, fwRepTapStep("amb-board", "amb-card", "AMB-OLD", "BUS-OLD", "dock-n",
		"2026-01-21T08:10:00+08:00", "board", 200), http.StatusCreated)
	request(t, h, fwRepTapStep("amb-alight", "amb-card", "AMB-OLD", "BUS-OLD", "dock-x",
		"2026-01-21T08:50:00+08:00", "alight", 0), http.StatusCreated)
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/cancellations", map[string]any{
		"run_id": "AMB-OLD", "at": "2026-01-21T12:00:00+08:00",
	}), http.StatusNoContent)
	fwRepPutRun(t, h, catalog.Run{
		ID: "AMB-A", Route: "A1", Carrier: "birch", Vehicle: "BUS-A",
		Start: time.Date(2026, 1, 21, 8, 5, 0, 0, fwRepZone()),
		End:   time.Date(2026, 1, 21, 9, 5, 0, 0, fwRepZone()),
		Stops: []string{"north", "junction"},
	})
	fwRepPutRun(t, h, catalog.Run{
		ID: "AMB-B", Route: "A1", Carrier: "cedar", Vehicle: "BUS-B",
		Start: time.Date(2026, 1, 21, 8, 10, 0, 0, fwRepZone()),
		End:   time.Date(2026, 1, 21, 9, 10, 0, 0, fwRepZone()),
		Stops: []string{"north", "junction"},
	})
	rcA := fwRepCredential("RC-A", "AMB-OLD", "AMB-A", "BUS-A",
		"2026-01-21T07:30:00+08:00", "2026-01-21T09:30:00+08:00")
	rcB := fwRepCredential("RC-B", "AMB-OLD", "AMB-B", "BUS-B",
		"2026-01-21T07:30:00+08:00", "2026-01-21T09:30:00+08:00")
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/replacements", rcA), http.StatusNoContent)
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/replacements", rcB), http.StatusNoContent)

	ambiguous := parse[events.Assignment](t, request(t, h, step{Method: "GET", Path: "/taps/amb-board"}, http.StatusOK))
	check(t, "ambiguous code", ambiguous.Issue, events.IssueReplacementAmbiguous)
	if len(ambiguous.Candidates) != 2 {
		t.Fatalf("want two matching vehicles/runs, got %+v", ambiguous.Candidates)
	}
	ids := []string{ambiguous.Candidates[0].RunID, ambiguous.Candidates[1].RunID}
	if ids[0] != "AMB-A" || ids[1] != "AMB-B" {
		t.Fatalf("candidates = %v, want [AMB-A AMB-B]", ids)
	}
	if ambiguous.IssueDetail == "" {
		t.Error("ambiguous assignment should detail the competing matches")
	}
	built := parse[journey.Result](t, request(t, h, step{Method: "GET", Path: "/journeys/amb-card"}, http.StatusOK))
	if len(built.Issues) != 2 {
		t.Fatalf("want two held issues, got %+v", built.Issues)
	}
	for _, issue := range built.Issues {
		check(t, "ambiguous issue code", issue.Code, events.IssueReplacementAmbiguous)
	}

	// Correct the second credential to the same actual run; the conflict clears.
	rcB["new_run_id"] = "AMB-A"
	rcB["vehicle"] = "BUS-A"
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/replacements", rcB), http.StatusNoContent)
	resolved := parse[events.Assignment](t, request(t, h, step{Method: "GET", Path: "/taps/amb-board"}, http.StatusOK))
	if resolved.Issue != "" || resolved.Carrier != "birch" || resolved.Replacement == nil {
		t.Fatalf("corrected credentials should resolve to AMB-A/birch: %+v", resolved)
	}
	check(t, "agreed trace credential", resolved.Replacement.CredentialID, "RC-A")
	preview := parse[clearing.Report](t, request(t, h, step{Method: "GET", Path: "/cycles/2026-01/preview"}, http.StatusOK))
	check(t, "resolved allocation", preview.Totals, clearing.Allocation{"birch": 200})
}

// TestFWRepActiveRunUnaffected verifies a replacement registry
// entry only redirects taps whose own run is cancelled.
func TestFWRepActiveRunUnaffected(t *testing.T) {
	h := httpapi.New(open(t, filepath.Join(t.TempDir(), "state.json")), fixedNow)
	fwRepFixture(t, h)
	fwRepPutRun(t, h, catalog.Run{
		ID: "ACTIVE-1", Route: "C1", Carrier: "alder", Vehicle: "BUS-ACTIVE",
		Start: time.Date(2026, 1, 22, 8, 0, 0, 0, fwRepZone()),
		End:   time.Date(2026, 1, 22, 9, 0, 0, 0, fwRepZone()),
		Stops: []string{"north", "junction"},
	})
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/replacements",
		fwRepCredential("RC-ANY", "ACTIVE-1", "ACTIVE-2", "BUS-OTHER",
			"2026-01-22T07:30:00+08:00", "2026-01-22T09:30:00+08:00")), http.StatusNoContent)
	request(t, h, fwRepTapStep("active-board", "active-card", "ACTIVE-1", "BUS-ACTIVE", "dock-n",
		"2026-01-22T08:10:00+08:00", "board", 100), http.StatusCreated)
	got := parse[events.Assignment](t, request(t, h, step{Method: "GET", Path: "/taps/active-board"}, http.StatusOK))
	if got.Issue != "" {
		t.Fatalf("active run tap must assign normally: %s", got.Issue)
	}
	check(t, "active carrier unchanged", got.Carrier, "alder")
	if got.Replacement != nil || got.OriginalCarrier != "alder" {
		t.Fatalf("replacement must not engage for an active run: %+v", got)
	}
}

// TestFWRepCancelEndpointAndGatewaySpellings exercises the convenience cancel route
// (empty body stamps the server clock) and tolerant credential field names.
func TestFWRepCancelEndpointAndGatewaySpellings(t *testing.T) {
	h := httpapi.New(open(t, filepath.Join(t.TempDir(), "state.json")), fixedNow)
	fwRepFixture(t, h)
	fwRepPutRun(t, h, fwRepJanOldRun())

	// Empty-body cancel uses the injected fixed clock.
	request(t, h, step{Method: http.MethodPost, Path: "/catalog/runs/FEED-01/cancel"}, http.StatusNoContent)
	cancellations := parse[map[string]catalog.Cancellation](t,
		request(t, h, step{Method: "GET", Path: "/catalog/cancellations"}, http.StatusOK))
	cancel, ok := cancellations["FEED-01"]
	if !ok {
		t.Fatalf("cancellation not recorded: %+v", cancellations)
	}
	if !cancel.At.Equal(fixedNow()) {
		t.Errorf("cancel time = %v, want fixed now %v", cancel.At, fixedNow())
	}
	catalogSnapshot := parse[catalog.Catalog](t, request(t, h, step{Method: "GET", Path: "/catalog"}, http.StatusOK))
	if run := catalogSnapshot.Runs["FEED-01"]; !run.Cancelled {
		t.Error("run publication should carry the cancelled marker")
	}

	// Gateway-style payload with alias field spellings is accepted and read
	// back under the canonical contract.
	payload := map[string]any{
		"id": "RC-GW", "cancelled_run_id": "FEED-01",
		"replacement_run_id": "FEED-01-R", "replacement_vehicle": "BUS-NEW",
		"effective_from": "2026-01-15T07:30:00+08:00",
		"effective_to":   "2026-01-15T09:30:00+08:00",
	}
	request(t, h, fwRepJSONStep(t, http.MethodPut, "/catalog/replacement-credentials", payload), http.StatusNoContent)
	replacements := parse[map[string]catalog.Replacement](t,
		request(t, h, step{Method: "GET", Path: "/catalog/replacements"}, http.StatusOK))
	rc, ok := replacements["RC-GW"]
	if !ok {
		t.Fatalf("replacement not stored: %+v", replacements)
	}
	check(t, "alias old run", rc.OldRunID, "FEED-01")
	check(t, "alias new run", rc.NewRunID, "FEED-01-R")
	check(t, "alias vehicle", rc.Vehicle, "BUS-NEW")

	// The substitution alias route serves the same registry.
	subs := request(t, h, step{Method: "GET", Path: "/catalog/substitutions"}, http.StatusOK)
	if !json.Valid(subs) {
		t.Fatal("substitutions alias did not return JSON")
	}
}
