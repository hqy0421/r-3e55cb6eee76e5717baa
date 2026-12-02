// Package events retains source taps and assigns them to published runs.
package events

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"fareweave/internal/catalog"
)

type Kind string

const (
	Board  Kind = "board"
	Alight Kind = "alight"
)

type Tap struct {
	ID      string    `json:"id"`
	Card    string    `json:"card"`
	RunID   string    `json:"run_id"`
	Vehicle string    `json:"vehicle"`
	Reader  string    `json:"reader"`
	Code    string    `json:"code"`
	At      time.Time `json:"at"`
	Kind    Kind      `json:"kind"`
	Paid    int64     `json:"paid_cents"`
}

type Assignment struct {
	Tap             Tap                            `json:"tap"`
	Stop            string                         `json:"stop,omitempty"`
	Position        int                            `json:"position"`
	ServiceDay      string                         `json:"service_day,omitempty"`
	Route           string                         `json:"route,omitempty"`
	Carrier         string                         `json:"carrier,omitempty"`
	Issue           string                         `json:"issue,omitempty"`
	IssueDetail     string                         `json:"issue_detail,omitempty"`
	OriginalRunID   string                         `json:"original_run_id,omitempty"`
	OriginalCarrier string                         `json:"original_carrier,omitempty"`
	Replacement     *ReplacementTrace              `json:"replacement,omitempty"`
	Candidates      []catalog.ReplacementCandidate `json:"candidates,omitempty"`
}

// ReplacementTrace records the credential that re-attributed a stale tap to
// the actual replacement run while keeping the cancelled shift traceable.
type ReplacementTrace struct {
	CredentialID string    `json:"credential_id"`
	OldRunID     string    `json:"old_run_id"`
	RunID        string    `json:"run_id"`
	Carrier      string    `json:"carrier"`
	Vehicle      string    `json:"vehicle,omitempty"`
	From         time.Time `json:"from"`
	To           time.Time `json:"to"`
}

const (
	// IssueReplacementMissing is raised when a cancelled-run tap has no
	// replacement credential that covers it inside the published window.
	IssueReplacementMissing = "replacement_evidence_missing"
	// IssueReplacementAmbiguous is raised when two or more replacement runs
	// or vehicles match the same cancelled-run tap.
	IssueReplacementAmbiguous = "replacement_ambiguous"
)

func (t Tap) Validate() error {
	if t.ID == "" || t.Card == "" || t.RunID == "" || t.Vehicle == "" ||
		t.Reader == "" || t.Code == "" || t.At.IsZero() {
		return fmt.Errorf("tap identity, card, run, vehicle, reader, code and time are required")
	}
	if t.Kind != Board && t.Kind != Alight {
		return fmt.Errorf("invalid tap kind %q", t.Kind)
	}
	if t.Paid < 0 || t.Paid > 1_000_000 || (t.Kind == Alight && t.Paid != 0) {
		return fmt.Errorf("invalid payment for %s tap", t.Kind)
	}
	return nil
}

// Add normalizes the occurrence time before comparing a retransmission.
func Add(index map[string]Tap, t Tap) (bool, error) {
	if err := t.Validate(); err != nil {
		return false, err
	}
	t.At = t.At.UTC()
	if old, exists := index[t.ID]; exists {
		old.At = old.At.UTC()
		if old != t {
			return false, fmt.Errorf("tap %q conflicts with stored evidence", t.ID)
		}
		return false, nil
	}
	index[t.ID] = t
	return true, nil
}

func Assign(c catalog.Catalog, tap Tap) Assignment {
	a := Assignment{Tap: tap, Position: -1}
	run, found := c.Runs[tap.RunID]
	if !found {
		a.Issue = "unknown_run"
		return a
	}
	// The cancelled run and its carrier remain the provenance of the raw
	// record regardless of any later re-attribution.
	a.OriginalRunID = run.ID
	a.OriginalCarrier = run.Carrier
	a.ServiceDay = catalog.ServiceDay(run.Start)
	a.Route, a.Carrier = run.Route, run.Carrier

	if c.IsCancelled(run.ID) {
		return assignCancelled(c, a, run, tap)
	}
	return assignToRun(c, a, run, tap, true)
}

// assignToRun resolves the reader stop against run and applies the gateway
// vehicle/time guards when guarded is true. When guarded is false the tap has
// been re-attributed on the strength of an explicit replacement credential:
// the stale gateway vehicle and the cancelled run's clock are not held against
// the effective replacement run; the alias stop and run topology still apply.
func assignToRun(c catalog.Catalog, a Assignment, run catalog.Run, tap Tap, guarded bool) Assignment {
	a.ServiceDay = catalog.ServiceDay(run.Start)
	a.Route, a.Carrier = run.Route, run.Carrier
	if guarded {
		switch {
		case tap.Vehicle != run.Vehicle:
			a.Issue = "vehicle_mismatch"
			return a
		case tap.At.Before(run.Start) || tap.At.After(run.End):
			a.Issue = "outside_run"
			return a
		}
	}
	stop, ok := c.Resolve(tap.Code, tap.At)
	if !ok {
		a.Issue = "unknown_stop_code"
		return a
	}
	a.Stop = stop
	a.Position = run.Position(stop)
	if a.Position == -1 {
		a.Issue = "stop_not_on_run"
	}
	return a
}

// assignCancelled applies the replacement decision table. A single proven
// match re-attributes the assignment to the actual replacement run; missing
// or ambiguous evidence suspends the tap as an issue instead of posting it.
func assignCancelled(c catalog.Catalog, a Assignment, old catalog.Run, tap Tap) Assignment {
	decision := c.ResolveReplacement(old.ID, tap.At, tap.Card, tap.ID)
	switch decision.Status {
	case catalog.ReplacementResolved:
		effective := decision.Run
		credential := decision.Credential
		a.Replacement = &ReplacementTrace{
			CredentialID: credential.ID,
			OldRunID:     old.ID,
			RunID:        effective.ID,
			Carrier:      effective.Carrier,
			Vehicle:      effective.Vehicle,
			From:         credential.From,
			To:           credential.To,
		}
		// Re-attribute stop, position, service day, route and carrier to the
		// actual connecting run; OriginalRunID/OriginalCarrier stay on a.
		return assignToRun(c, a, effective, tap, false)
	case catalog.ReplacementAmbiguous:
		a.Issue = IssueReplacementAmbiguous
		a.Candidates = decision.Candidates
		a.IssueDetail = describeCandidates(decision.Candidates)
		return a
	default:
		a.Issue = IssueReplacementMissing
		a.IssueDetail = fmt.Sprintf(
			"cancelled run %q has no replacement credential covering %s for card %q tap %q",
			old.ID, tap.At.UTC().Format(time.RFC3339), tap.Card, tap.ID)
		return a
	}
}

func describeCandidates(candidates []catalog.ReplacementCandidate) string {
	parts := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		parts = append(parts, fmt.Sprintf(
			"credential %s -> run %s carrier %s vehicle %s",
			candidate.CredentialID, candidate.RunID, candidate.Carrier, candidate.Vehicle))
	}
	return fmt.Sprintf("%d replacement runs match: %s", len(candidates), strings.Join(parts, "; "))
}

// Ordered provides the same event order for card inspection and settlement.
func Ordered(c catalog.Catalog, taps map[string]Tap, card string) []Assignment {
	rows := make([]Assignment, 0)
	for _, t := range taps {
		if card == "" || t.Card == card {
			rows = append(rows, Assign(c, t))
		}
	}
	slices.SortFunc(rows, func(a, b Assignment) int {
		if cmp := a.Tap.At.Compare(b.Tap.At); cmp != 0 {
			return cmp
		}
		if a.Tap.Kind != b.Tap.Kind {
			if a.Tap.Kind == Alight {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Tap.ID, b.Tap.ID)
	})
	return rows
}
