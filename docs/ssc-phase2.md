# Smart Self-Checkout (Phase 2: Exit Conveyor Simulator) — System Specification

> **Architecture**: [Phase 1](ssc-phase1.md) shopper app + desktop exit simulator + Go API<br>
> **Tech Stack**: React Native + Expo Web | Go | PostgreSQL 16<br>
> **Base Path**: `/api/v1` | **Format**: `application/json` | **Time**: RFC 3339 UTC

After payment, the shopper places items on one simulated conveyor belt. A fixed reader automatically scans each unit as it passes. The backend compares quantities by barcode. No login, manual approval or physical scanner is required.

---

## 1. Core Workflows

```mermaid
flowchart TD
    A["Phase 1 · Paid receipt"] --> W5["W5 · Validate Exit QR"]
    W5 -->|Invalid| Stop["Show reason and stop"]
    W5 -->|Valid| W6["W6 · Load items onto the conveyor"]
    W6 --> R["Belt moves items past the reader"]
    R -->|Unreadable| P["Pause and reposition item"]
    P --> R
    R -->|All items read| W7["W7 · Compare quantities by barcode"]
    W7 -->|MATCH| Exit["Record exit and allow passage"]
    W7 -->|MISMATCH| W8["W8 · Show differences"]
    W8 -->|Rescan items with same QR| W6
    W8 -->|Cancel session| Reset["Clear session and wait for Exit QR"]
    Reset --> W5
```

### Workflow 5: Validate Exit QR
1. Once Phase 1 confirms PAID, the app displays the Exit QR. The shopper copies `receipt.exit_qr_payload` from tab A into `/exit-simulator` in tab B to simulate reading it.
2. Call `POST /exit-simulator/preview`. Keep the validated QR and expiry in tab B memory for this session. Preview neither reveals purchased items nor consumes the QR.

### Workflow 6: Load the Conveyor & Scan Automatically
1. Load `GET /exit-simulator/products`. Check QR expiry after loading and before adding items. Use `HEAD /exit-simulator/products` if timing is uncertain. Load units independently of the receipt, each with a local ID. Loading does not count as scanning. Accept manual barcodes for inactive or unknown items and clear input only on success.
2. **Start conveyor** locks the non-empty batch and calls `/verify` with `action: start`, the cached QR and a fresh key. Start only after server approval. Count each unit ID once at the reader, including identical products.
3. If a read fails, pause the belt and retry that unit after repositioning it. Never skip an unread item. Keep readable but unknown barcodes for comparison.
4. After the last unit clears the reader, stop the belt and automatically trigger W7 once. Canceling before submission clears the batch and QR, then returns to W5.

### Workflow 7: Compare & Confirm Exit
1. Enter `VERIFYING`. Disable edits, cancel and restart. Before sending, save the key, signed scan token and ordered barcodes in tab B's `sessionStorage`. Submit `action: finish` to `/verify` with the same key.
2. On timeout, 5xx or refresh, retry the saved request unchanged, even after expiry. Ignore stale responses. Keep pending data until a definitive result. On 409 or 410, stop and clear the session.
3. On `MATCH` (201 or replayed 200), claim `attempt_id` in IndexedDB before replacing `PENDING` with `OPEN(attempt_id)` in the same `sessionStorage` entry. If the transaction aborts, keep `PENDING` for retry. Only the tab that first claims the attempt announces opening. Other tabs sharing that database and page reloads show confirmation only. Reset for the next shopper.

### Workflow 8: Resolve Discrepancies & Rescan
1. On `MISMATCH`, save `RESCAN(order_id)` in `sessionStorage`, block exit and show the expected, scanned and missing or extra quantities per barcode. Immediately display both **Quét lại hàng hóa** and **Hủy phiên** buttons on the warning screen.
2. **Rescan items** checks the current receipt, even after a replayed mismatch. If the finish response lists `HEAD` in `Allow`, call `HEAD /exit-simulator/verify` with the scan token. Otherwise use `HEAD /exit-simulator/products` only if expiry is uncertain.
   - End the session if expired or already confirmed. If the check fails or remains inconclusive, keep the warning and allow retry or cancellation.
   - If valid, keep the QR, clear the belt and scan list, remove unpaid items and reload the full corrected batch. Repeat W6–W7 with a new key and no new preview. Only if refresh erased the QR, return to W5 for the same receipt. Additional payment is out of scope.
3. **Cancel session** clears the QR, scan list and results. Return to W5. The shopper may present the same QR again while it remains valid and unused.

---

## 2. Database Schema (PostgreSQL)

Add `infra/migrations/004_exit_scan_attempts.sql`. Keep Phase 1 tables unchanged.

```sql
-- +goose Up
CREATE TABLE exit_scan_attempts (
    id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id          VARCHAR(64) NOT NULL REFERENCES orders(id),
    store_id          VARCHAR(32) NOT NULL CHECK (btrim(store_id) <> ''),
    idempotency_key   UUID NOT NULL UNIQUE,
    scanned_barcodes  JSONB NOT NULL CHECK (
        jsonb_typeof(scanned_barcodes) = 'array' AND
        jsonb_array_length(scanned_barcodes) > 0
    ),
    comparison        JSONB NOT NULL CHECK (
        jsonb_typeof(comparison) = 'array' AND
        jsonb_array_length(comparison) > 0
    ),
    result            VARCHAR(8) NOT NULL CHECK (result IN ('MATCH', 'MISMATCH')),
    checked_at        TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);

CREATE UNIQUE INDEX uq_exit_match_order
    ON exit_scan_attempts(order_id) WHERE result = 'MATCH';
CREATE INDEX idx_exit_attempt_history
    ON exit_scan_attempts(order_id, checked_at DESC);
```

---

## 3. REST API Contracts (`/api/v1`)

All endpoints work without an account. Preview and scan start use the signed Phase 1 Exit QR. Both verify actions share one UUID v4 key per batch. Deduplicate finish requests only.

| Method & Path | Required Headers | Request Body | Response |
| :--- | :--- | :--- | :--- |
| `GET /exit-simulator/products` | — | — | `200` `{ items: [{ barcode, name }] }` (active products sorted by barcode) |
| `HEAD /exit-simulator/products` | — | — | `200`, no body |
| `HEAD /exit-simulator/verify` | `Authorization: Bearer <scan_token>` | — | `200` if eligible. No body, QR or new attempt |
| `POST /exit-simulator/preview` | — | `{ exit_qr_payload }` | `200` `{ order_id, exit_expires_at }` |
| `POST /exit-simulator/verify` | `Idempotency-Key` | `{ action: "start", exit_qr_payload }` | `200` `{ scan_token, finish_by }` |
| `POST /exit-simulator/verify` | `Idempotency-Key` | `{ action: "finish", scan_token, scanned_barcodes: string[] }` | `201` `{ attempt_id, order_id, checked_at, result, comparison: Row[] }` for MATCH or MISMATCH. Replay returns `200` |

Successful responses to `POST /exit-simulator/preview` and both `HEAD` requests expose `X-Exit-Server-Time` (PostgreSQL clock, RFC 3339 UTC) and set `Cache-Control: no-store`.

**Row** = `{ barcode, product_name, expected, scanned, delta, status }`. Use snapshot names, then catalog names for unexpected items, or null if unknown.

**Errors** use `{ error, confirmed_at? }` for GET and POST. Include `confirmed_at` only for an already confirmed exit. `HEAD` has no body. `HEAD /exit-simulator/verify` returns `X-Exit-Error` for `EXIT_ALREADY_CONFIRMED` (409) or `EXIT_QR_EXPIRED` (410).

| HTTP | Error codes |
| :--- | :--- |
| 400 / 403 | `INVALID_REQUEST` / `STORE_MISMATCH` |
| 409 / 410 | `EXIT_ALREADY_CONFIRMED` or `IDEMPOTENCY_CONFLICT` / `EXIT_QR_EXPIRED` or `SCAN_DEADLINE_EXCEEDED` |
| 422 | `INVALID_EXIT_QR` or `ORDER_NOT_PAID` |
| 500 / 503 | `INTERNAL_ERROR` / `SERVICE_UNAVAILABLE` |

---

## 4. Core Business Rules

1. **QR validation.** At preview and start, check [Phase 1 signature](../backend/pkg/exitqr/exitqr.go), order ID, PAID, UTC paid_at to the second, store, prior exit and expiry. The simulator and Phase 2 API must never persist or log raw QR data. Phase 1 receipt storage stays unchanged.
2. **Timing.** Start before QR expiry. If start times out, discard the key and request a fresh start. The server signs order, store, key, start time and `finish_by = start time + EXIT_SCAN_MAX_SECONDS` into a scan token. Configure a positive duration. Allow that batch to finish after QR expiry but before `finish_by`. MISMATCH never extends QR validity. Expiry blocks new starts, never pending retries.
3. **Comparison.** Trim each barcode (1–64 characters). Compare the union of purchased and scanned codes, counting absent codes as zero. For `delta = scanned - expected`, zero means MATCH, negative MISSING, positive EXCESS or UNEXPECTED if expected is zero. Every row must match. Equal totals alone are insufficient.
4. **Atomicity.** On finish, lock the order with `SELECT ... FOR UPDATE`, revalidate and insert one attempt in a transaction. Allow multiple MISMATCH results and at most one MATCH per order. Never change payment, order status or stock.
5. **Finish retries.** Validate token signature, key, store and paid order. Before checking prior exit or deadline, return the saved result and `attempt_id` (200) for the same key, order and ordered barcodes. Changed input returns 409. Only finish writes an attempt.
6. **Demo configuration.** Development only. Gate scanner API, web UI and simulated payment separately with `ENABLE_EXIT_SIMULATOR`, `EXPO_PUBLIC_ENABLE_EXIT_SIMULATOR` and `ENABLE_DEMO_PAYMENT` (off by default). Disabled routes return 404. Configure `EXIT_QR_TTL_MINUTES` separately from payment expiry (suggested 30). Keep placeholders blank in `.env.example`.

---

## 5. Team Roles & Responsibilities (4-Person Split)

| Role | Primary Ownership | Core Responsibilities | Definition of Done (DoD) |
| :--- | :--- | :--- | :--- |
| **1. Platform / DevOps** | Infra, CI | Migration 004, demo config, migrate each CI database | Fresh install and upgrade from 003 work. Required DB tests run |
| **2. Backend** | Go API, `docs/api-contracts.json` | Implement exit simulator endpoints, QR validation, comparison and atomic retries | Concurrent scans yield one MATCH. Phase 1 data stays intact |
| **3. Frontend** | Expo Web | Receipt copy, conveyor motion, automatic reads, pause, rescan and cancel | Shopper completes W5–W8 with one QR scan |
| **4. QA / Simulation** | `tests/`, demo scenarios | Test belt timing, failed reads, automatic submission and DB invariants | Document passing W1–W8 with real PostgreSQL |

---

## 6. Tech Stack & Testing Strategy

| Layer | Technology & Libraries | Coverage |
| :--- | :--- | :--- |
| Backend | Go, chi, pgx/v5, httptest | Invalid QR, wrong store, unpaid orders, expiry mid-scan, finish deadline and replay after expiry |
| Frontend | Expo Web, TypeScript, Jest | Empty belt, duplicate units, failed reads, manual entry, VERIFYING locks, refresh after lost MATCH and single gate opening |
| Database & CI | PostgreSQL 16, Docker Compose, GitHub Actions | Migration, concurrent confirmation, replay, conflicting keys, unchanged stock and payments |
| E2E | Live Go API + desktop browser | Paid A×2, B×1 → preview once → load A,B,C → MISMATCH → rescan B,A,A with the same QR and a new key → MATCH → reuse QR → 409 |
