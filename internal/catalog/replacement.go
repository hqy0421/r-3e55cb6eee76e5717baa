package catalog

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// Cancellation records that a published run (a scheduled shift) was called
// off. The run itself stays in the catalog so its number and carrier remain
// traceable after cancellation.
type Cancellation struct {
	RunID  string    `json:"run_id"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"`
}

// Replacement is an explicit replacement-connecting credential (替代接驳凭证).
// It proves that taps still carrying a cancelled run's number were actually
// carried by NewRunID, and it defines the published window [From, To] in which
// the substitution relationship is effective.
//
// Card and TapID optionally narrow the credential to one passenger or one raw
// tap; when both are empty the credential applies to every stale tap of
// OldRunID inside the window.
type Replacement struct {
	ID       string    `json:"id"`
	OldRunID string    `json:"old_run_id"`
	NewRunID string    `json:"new_run_id"`
	Vehicle  string    `json:"vehicle,omitempty"`
	Card     string    `json:"card,omitempty"`
	TapID    string    `json:"tap_id,omitempty"`
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	IssuedAt time.Time `json:"issued_at,omitempty"`
	Note     string    `json:"note,omitempty"`
}

// ReplacementCandidate is one effective replacement run that evidence matches.
type ReplacementCandidate struct {
	CredentialID string `json:"credential_id"`
	RunID        string `json:"run_id"`
	Route        string `json:"route,omitempty"`
	Carrier      string `json:"carrier"`
	Vehicle      string `json:"vehicle"`
}

const (
	// ReplacementResolved means exactly one replacement run matches.
	ReplacementResolved = "resolved"
	// ReplacementMissing means no usable credential covers the tap/window.
	ReplacementMissing = "evidence_missing"
	// ReplacementAmbiguous means two or more distinct replacement runs or
	// vehicles match the same tap.
	ReplacementAmbiguous = "ambiguous"
)

// ReplacementDecision is the deterministic outcome of matching one stale tap.
type ReplacementDecision struct {
	Status      string
	Run         Run
	Credential  Replacement
	Credentials []Replacement
	Candidates  []ReplacementCandidate
}

// PutCancellation publishes (or corrects by run ID) a shift cancellation.
func (c *Catalog) PutCancellation(x Cancellation) error {
	if x.RunID == "" {
		return errors.New("cancellation requires run_id")
	}
	if x.At.IsZero() {
		return errors.New("cancellation requires at")
	}
	x.At = x.At.UTC()
	if c.Cancellations == nil {
		c.Cancellations = make(map[string]Cancellation)
	}
	c.Cancellations[x.RunID] = x
	return nil
}

// PutReplacement publishes (or corrects by credential ID) a replacement
// credential and its effective published window.
func (c *Catalog) PutReplacement(r Replacement) error {
	if r.ID == "" || r.OldRunID == "" {
		return errors.New("replacement requires id and old_run_id")
	}
	if r.NewRunID == "" && r.Vehicle == "" {
		return errors.New("replacement requires new_run_id or a matching vehicle")
	}
	if r.From.IsZero() || !r.To.After(r.From) {
		return errors.New("replacement requires a published window with from before to")
	}
	r.From, r.To = r.From.UTC(), r.To.UTC()
	if !r.IssuedAt.IsZero() {
		r.IssuedAt = r.IssuedAt.UTC()
	}
	if c.Replacements == nil {
		c.Replacements = make(map[string]Replacement)
	}
	c.Replacements[r.ID] = r
	return nil
}

// IsCancelled reports whether runID has a published cancellation or carries
// the cancelled marker on its current run publication.
func (c Catalog) IsCancelled(runID string) bool {
	if _, ok := c.Cancellations[runID]; ok {
		return true
	}
	if r, ok := c.Runs[runID]; ok && r.Cancelled {
		return true
	}
	return false
}

// MatchingCredentials returns the credentials for oldRunID whose published
// window contains at and whose optional card/tap scope matches the tap.
func (c Catalog) MatchingCredentials(oldRunID string, at time.Time, card, tapID string) []Replacement {
	at = at.UTC()
	matches := make([]Replacement, 0)
	for _, r := range c.Replacements {
		if r.OldRunID != oldRunID {
			continue
		}
		// The substitution relationship is effective only inside its window.
		if at.Before(r.From) || at.After(r.To) {
			continue
		}
		if r.TapID != "" && r.TapID != tapID {
			continue
		}
		if r.Card != "" && r.Card != card {
			continue
		}
		matches = append(matches, r)
	}
	slices.SortFunc(matches, func(a, b Replacement) int {
		return strings.Compare(a.ID, b.ID)
	})
	return matches
}

// ResolveReplacement implements the attribution decision table for a tap that
// still carries a cancelled run number:
//
//	zero usable targets  -> ReplacementMissing (hold)
//	one distinct target -> ReplacementResolved
//	two+ distinct targets -> ReplacementAmbiguous (hold)
func (c Catalog) ResolveReplacement(oldRunID string, at time.Time, card, tapID string) ReplacementDecision {
	creds := c.MatchingCredentials(oldRunID, at, card, tapID)
	d := ReplacementDecision{Status: ReplacementMissing, Credentials: creds}

	candidates := make(map[string]ReplacementCandidate)
	order := make([]string, 0)
	add := func(cred Replacement, run Run) {
		if _, seen := candidates[run.ID]; seen {
			return
		}
		candidates[run.ID] = ReplacementCandidate{
			CredentialID: cred.ID, RunID: run.ID, Route: run.Route,
			Carrier: run.Carrier, Vehicle: run.Vehicle,
		}
		order = append(order, run.ID)
	}

	for _, cred := range creds {
		switch {
		case cred.NewRunID != "":
			// An explicit actual shift is the authoritative proof.
			if run, ok := c.Runs[cred.NewRunID]; ok {
				add(cred, run)
			}
		case cred.Vehicle != "":
			// A vehicle-only credential matches the published run(s) of
			// that replacement vehicle; overlapping runs create ambiguity.
			for _, run := range c.Runs {
				if run.Vehicle == cred.Vehicle {
					add(cred, run)
				}
			}
		}
	}

	if len(order) == 0 {
		return d
	}
	slices.Sort(order)
	for _, id := range order {
		d.Candidates = append(d.Candidates, candidates[id])
	}
	if len(order) > 1 {
		d.Status = ReplacementAmbiguous
		return d
	}

	run := c.Runs[order[0]]
	d.Status = ReplacementResolved
	d.Run = run
	for _, cred := range creds {
		if cred.NewRunID == run.ID {
			d.Credential = cred
			break
		}
		if cred.NewRunID == "" && cred.Vehicle != "" && run.Vehicle == cred.Vehicle {
			d.Credential = cred
			break
		}
	}
	return d
}

// UnmarshalJSON accepts the canonical contract plus the common field spellings
// used by gateway and replacement-operator payloads.
func (r *Replacement) UnmarshalJSON(data []byte) error {
	type canonical Replacement
	var aux struct {
		canonical
		CredentialID     string    `json:"credential_id"`
		VoucherID        string    `json:"voucher_id"`
		CancelledRunID   string    `json:"cancelled_run_id"`
		CanceledRunID    string    `json:"canceled_run_id"`
		OriginalRunID    string    `json:"original_run_id"`
		ReplacementRunID string    `json:"replacement_run_id"`
		ActualRunID      string    `json:"actual_run_id"`
		TargetRunID      string    `json:"target_run_id"`
		ReplacementVeh   string    `json:"replacement_vehicle"`
		ActualVeh        string    `json:"actual_vehicle"`
		CardID           string    `json:"card_id"`
		Tap              string    `json:"tap"`
		EffectiveFrom    time.Time `json:"effective_from"`
		ValidFrom        time.Time `json:"valid_from"`
		WindowStart      time.Time `json:"window_start"`
		Start            time.Time `json:"start"`
		EffectiveTo      time.Time `json:"effective_to"`
		ValidTo          time.Time `json:"valid_to"`
		WindowEnd        time.Time `json:"window_end"`
		End              time.Time `json:"end"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*r = Replacement(aux.canonical)
	if r.ID == "" {
		r.ID = firstNonEmpty(aux.CredentialID, aux.VoucherID)
	}
	if r.OldRunID == "" {
		r.OldRunID = firstNonEmpty(aux.CancelledRunID, aux.CanceledRunID, aux.OriginalRunID)
	}
	if r.NewRunID == "" {
		r.NewRunID = firstNonEmpty(aux.ReplacementRunID, aux.ActualRunID, aux.TargetRunID)
	}
	if r.Vehicle == "" {
		r.Vehicle = firstNonEmpty(aux.ReplacementVeh, aux.ActualVeh)
	}
	if r.Card == "" {
		r.Card = aux.CardID
	}
	if r.TapID == "" {
		r.TapID = aux.Tap
	}
	if r.From.IsZero() {
		r.From = firstTime(aux.EffectiveFrom, aux.ValidFrom, aux.WindowStart, aux.Start)
	}
	if r.To.IsZero() {
		r.To = firstTime(aux.EffectiveTo, aux.ValidTo, aux.WindowEnd, aux.End)
	}
	return nil
}

// MarshalJSON emits the canonical fields together with the most common alias
// spellings so gateway-side consumers can read the credential either way.
func (r Replacement) MarshalJSON() ([]byte, error) {
	type canonical Replacement
	raw, err := json.Marshal(canonical(r))
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if r.ID != "" {
		out["credential_id"] = r.ID
	}
	if r.OldRunID != "" {
		out["cancelled_run_id"] = r.OldRunID
		out["original_run_id"] = r.OldRunID
	}
	if r.NewRunID != "" {
		out["replacement_run_id"] = r.NewRunID
		out["actual_run_id"] = r.NewRunID
	}
	if r.Vehicle != "" {
		out["replacement_vehicle"] = r.Vehicle
	}
	if !r.From.IsZero() {
		out["effective_from"] = r.From
	}
	if !r.To.IsZero() {
		out["effective_to"] = r.To
	}
	return json.Marshal(out)
}

// UnmarshalJSON accepts the common cancellation payload spellings.
func (x *Cancellation) UnmarshalJSON(data []byte) error {
	type canonical Cancellation
	var aux struct {
		canonical
		ID          string    `json:"id"`
		CancelledAt time.Time `json:"cancelled_at"`
		CanceledAt  time.Time `json:"canceled_at"`
		Time        time.Time `json:"time"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*x = Cancellation(aux.canonical)
	if x.RunID == "" {
		x.RunID = aux.ID
	}
	if x.At.IsZero() {
		x.At = firstTime(aux.CancelledAt, aux.CanceledAt, aux.Time)
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func firstTime(values ...time.Time) time.Time {
	for _, v := range values {
		if !v.IsZero() {
			return v
		}
	}
	return time.Time{}
}
