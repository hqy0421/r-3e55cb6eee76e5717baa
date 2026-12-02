# FareWeave

FareWeave is a small HTTP service for a synthetic bus network. It keeps raw vehicle taps, assigns them to scheduled runs, reconstructs paid and free-transfer legs, and posts cents owed to carriers. The checked-in service and its tests use synthetic data.

## Run

Go 1.23 or later is required. No third-party Go modules or external services are needed.

```sh
go build ./...
go test -count=1 ./...
go run ./cmd/fareweave -ledger var/demo.json -first-cycle 2026-01
```

With a fresh ledger, replay the example from another terminal using Python 3.

```sh
python3 samples/replay.py http://127.0.0.1:8080
```

The replay modifies and closes cycles in that ledger. Use a new path for each repetition. Restarting the server with the same path and first cycle restores its records.

## Operating desk

| Request | Effect |
| --- | --- |
| `GET /health` | Check service readiness. |
| `GET /catalog` | Read the alias history and current runs. |
| `PUT /catalog/aliases` | Publish a reader code → station mapping effective from a timestamp. Equal code and start replace that mapping. |
| `PUT /catalog/runs` | Publish or correct a run by ID. Run records carry a vehicle, route, carrier, inclusive time range and ordered unique stops. A run may carry `"cancelled": true` (and optional `"cancelled_at"`). |
| `POST /catalog/runs/{id}/cancel` | Mark a run cancelled; an empty or partial JSON body is accepted and the server stamps `at` with its clock when omitted. |
| `PUT /catalog/cancellations` | Publish a cancellation `{run_id, at, reason?}` by run ID; repeating the same run ID replaces it. |
| `PUT /catalog/replacements` | Publish or correct a replacement-connecting credential `{id, old_run_id, new_run_id, vehicle?, card?, tap_id?, from, to, note?}`. `from`/`to` is the published window; the credential may be scoped to one card or tap. `POST` and the aliases `/catalog/substitutions` and `/catalog/replacement-credentials` accept the same records (including `cancelled_run_id`/`replacement_run_id`/`effective_from` spellings). |
| `GET /catalog/cancellations` / `GET /catalog/replacements` | Read the cancellation and credential registries (also included in `GET /catalog`). |
| `POST /taps` | Record one raw tap. New evidence returns 201, identical replay 200, and a competing payload with the same ID 409. |
| `GET /taps/{id}` | Read a raw tap together with current assignment or its issue. |
| `GET /journeys/{card}` | Reconstruct the card's journeys and list unresolved evidence. |
| `GET /cycles` | Read the next monthly cycle, closed months and ledger revision. |
| `GET /cycles/{cycle}/preview` | Calculate the next open month's changes without saving them. |
| `POST /cycles/{cycle}/close` | Post that month and store its receipt. Repeating a completed close returns its original receipt. |
| `GET /cycles/{cycle}` | Retrieve the immutable closed receipt. |
| `GET /cycles/{cycle}/reconciliation` | Compare frozen line items with cycle totals and read opening and closing balances. |

Requests use JSON. `samples/month-end.json` contains the exact method, path and payload for each step. Timestamps use RFC 3339. Money uses integer cents. Resolution follows the reader alias effective at the tap instant. Run start determines the operating date, using UTC+08:00 and a 04:00 cutoff. Unknown runs and bad assignments remain visible for future correction. Run corrections replace the current published version and replay raw taps while closed receipts stay fixed.

A positive boarding opens a new journey. A zero-paid boarding joins the current journey within 90 minutes of its first boarding when the previous leg has ended at the same station. Alights must be later than the corresponding boarding and farther along its run. For simultaneous records, alights sort before boards, then IDs sort lexically within each kind. A missing alight gives the leg one provisional station interval of weight. Aggregated carrier weights divide the first payment, with remaining cents going to the largest fractional remainders and carrier ID breaking ties.

During a month preview, eligible events come from that or an earlier operating month. The service subtracts cumulative frozen postings from the current target for each journey and carrier. A later month can carry positive and negative changes for an old journey, including a reversal when corrected evidence invalidates the original posting. The sample initially posts January's 500 cents entirely to Alder. The late alight lets Birch's February leg join that journey. February posts Alder −167 and Birch +167, producing cumulative balances of Alder 333 and Birch 167. March has no repeated adjustment.

When a run (班次) is cancelled, the gateway can still deliver taps carrying the old run number. Such a tap is resolved through the replacement credential registry instead of the normal vehicle/time guards: a credential matching the cancelled run, whose published `[from, to]` window contains the tap instant and whose optional `card`/`tap_id` scope matches, proves the actual replacement run. With exactly one distinct replacement run (or vehicle) the assignment is re-attributed to that run — its stop positions, service day, route and carrier drive journey weights and allocation — while the raw tap, `original_run_id`, `original_carrier` and the `replacement` trace keep the old shift number and original carrier traceable. The substitution is effective only inside the published window. No usable credential raises `replacement_evidence_missing`; two or more distinct matching replacement runs or vehicles raise `replacement_ambiguous` with the competing candidates. Either hold code makes the tap visible in `GET /taps/{id}`, `GET /journeys/{card}` and cycle preview `issues`, and it produces no posting until the evidence is published or corrected (re-PUT a credential with the same ID to resolve a conflict), after which raw taps replay automatically.

Cancelling a run whose cycle was already closed uses the same adjustment mechanism as a late correction: the frozen receipt stays unchanged, and the next open (pending-sealing) cycle preview subtracts the old carrier's frozen posting from the re-attributed target. For example `samples/replacement.json` closes January with 500 cents to alder on `FEED-01`; cancelling that run and proving `FEED-01-R` (birch) with credential `RC-1` makes February post alder −500 and birch +500, so the February reconciliation opens at alder 500 and closes at birch 500 with no difference. `samples/replacement-holds.json` demonstrates the missing-evidence and two-vehicle ambiguity holds and their later resolution. Replay either with `python3 samples/replay.py http://127.0.0.1:8080 samples/replacement.json` (the second argument is the scenario path; it defaults to `samples/month-end.json`).

The on-disk file is owned by one server process. In that process requests read consistent snapshots and writes are serialized, then replace the ledger with a complete file. Keep the local files on the same filesystem and use the default loopback bind for the example. The built-in health endpoint and HTTP tests need no network beyond the optional replay against localhost.
