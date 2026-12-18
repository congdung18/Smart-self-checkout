# Phase 2 Work Plan — Parallel 4-Person Execution Guide

> **Authoritative Spec:** [docs/ssc-phase2.md](ssc-phase2.md) (Phase 2: Exit Conveyor Simulator)  
> **Repo Rules:** [AGENTS.md](../AGENTS.md)  
> **Purpose:** Give each teammate (and their coding agent) strict file ownership, exact branch names, merge order, and verification commands so all 4 roles can build Phase 2 in parallel with zero merge conflicts.

---

## 1. Execution & Merge Order

**Prerequisite:** Squash & merge **PR #19** (`docs/ssc-phase2.md`) and **PR #20** (`backend-verify` CI migrations) into `main` first.

```mermaid
flowchart TD
    M["Step 0: Merge PR #19 + PR #20 into main"]
    M --> R1["Step 1: Role 1 — DevOps\nfeat/phase2-infra-migration"]
    R1 --> R2["Step 2a: Role 2 — Go Backend\nfeat/phase2-backend-exit"]
    R1 --> R3["Step 2b: Role 3 — Expo Web Frontend\nfeat/phase2-frontend-conveyor"]
    R2 --> R4["Step 3: Role 4 — QA & Live Demo\ntest/phase2-exit-qa-suite"]
    R3 --> R4
```

- **Role 1 merges first** so `004_exit_scan_attempts.sql`, `.env.example`, and CI flags are on `main`.
- **Roles 2 and 3 work in parallel** against the locked Section 3 REST contracts in [docs/ssc-phase2.md](ssc-phase2.md).
- **Role 4** writes tests in parallel and runs the final live `W1–W8` verification after Roles 2 and 3 merge.

---

## 2. Strict File Ownership Matrix (Do Not Edit Outside Your Scope)

| Role | Owner | Branch Name | Owned Files / Directories |
| :--- | :--- | :--- | :--- |
| **1. Platform / DevOps** | Nguyễn Công Dũng (`congdung18`) | `feat/phase2-infra-migration` | `infra/migrations/004_exit_scan_attempts.sql`, `.env.example`, `.github/workflows/ci.yml`, `README.md`, `docs/ssc-phase1.md` |
| **2. Backend (Go)** | Nguyễn Văn Hạ (`havanng0201-lgtm`) | `feat/phase2-backend-exit` | `backend/**`, `docs/api-contracts.json` |
| **3. Frontend (Expo Web)** | Phạm Võ Đức (`DucPham-it`) | `feat/phase2-frontend-conveyor` | `frontend/**` |
| **4. QA / Simulation** | Nguyễn Phan Khánh Đăng (`DangSkywalker`) | `test/phase2-exit-qa-suite` | `tests/**` |

---

## 3. Global Guardrails for All Agents

1. **Follow `docs/ssc-phase2.md` strictly** — do not invent extra tables, staff login/auth, manual override endpoints, or multi-branch refactors.
2. **Never modify Phase 1 tables or data during exit verification:** `orders`, `order_items`, `products.stock`, and `payment_transactions` must stay untouched across `preview`, `start`, `finish` (`MATCH` / `MISMATCH`), and retries.
3. **Never hardcode secrets, URLs, or credentials** — keep placeholders blank in `.env.example`.
4. **Never log or persist raw `exit_qr_payload`:**
   - Backend must never log or store raw QR payloads.
   - Frontend keeps validated QR + `exit_expires_at` in tab memory only; `sessionStorage` stores only pending finish retry state (`idempotency_key`, `scan_token`, `scanned_barcodes`).
5. **Default-off demo/simulator gates:** `ENABLE_DEMO_PAYMENT`, `ENABLE_EXIT_SIMULATOR`, and `EXPO_PUBLIC_ENABLE_EXIT_SIMULATOR` must default to `false` (disabled API routes return `404`).
6. **Git discipline:** Never push directly to `main`; use `action: brief introduction` commit messages; target **Squash and merge**.

---

## 4. Detailed Role Assignments

### Role 1 — Platform / DevOps (`congdung18`)
- **Branch:** `feat/phase2-infra-migration`
- **Tasks:**
  1. Create `infra/migrations/004_exit_scan_attempts.sql` using the exact DDL in `docs/ssc-phase2.md` Section 2 (`exit_scan_attempts`, `uq_exit_match_order`, `idx_exit_attempt_history`).
  2. Add blank placeholders to `.env.example`:
     - `ENABLE_DEMO_PAYMENT=`
     - `ENABLE_EXIT_SIMULATOR=`
     - `EXPO_PUBLIC_ENABLE_EXIT_SIMULATOR=`
     - `EXIT_QR_TTL_MINUTES=`
     - `EXIT_SCAN_MAX_SECONDS=`
  3. Update `qa-verify` in `.github/workflows/ci.yml` to set:
     - `ENABLE_DEMO_PAYMENT: "true"` (required so existing Phase 1 simulated-pay QA tests keep passing once Role 2 gates `/orders/{id}/pay`)
     - `ENABLE_EXIT_SIMULATOR: "true"`
     - `EXIT_QR_TTL_MINUTES: "30"`
     - `EXIT_SCAN_MAX_SECONDS: "120"`
  4. Update `README.md` Quick Start with Phase 2 env vars and `004` migration note.
  5. Sync `docs/ssc-phase1.md` with actual implemented libraries (`pgx/v5`, `expo-camera`, `expo-audio`) and `003_checkout_idempotency.sql`.
- **Verification (DoD):**
  - Fresh DB init (`docker compose down -v && docker compose up -d`) applies `001`–`004` cleanly.
  - Upgrade path (`001`–`003` already applied → apply `004`) succeeds with `ON_ERROR_STOP=1`.
  - All CI jobs (`db-verify`, `backend-verify`, `frontend-verify`, `qa-verify`) pass.

---

### Role 2 — Go Backend (`havanng0201-lgtm`)
- **Branch:** `feat/phase2-backend-exit`
- **Tasks:**
  1. **Config (`backend/internal/config`):**
     - Add `EnableDemoPayment` (`ENABLE_DEMO_PAYMENT`, default `false`), `EnableExitSimulator` (`ENABLE_EXIT_SIMULATOR`, default `false`), `ExitQRTTL` (`EXIT_QR_TTL_MINUTES`, suggested default `30m`), and `ExitScanMaxDuration` (`EXIT_SCAN_MAX_SECONDS`, must be positive).
     - Gate `POST /api/v1/orders/{id}/pay` behind `EnableDemoPayment` and `/api/v1/exit-simulator/*` behind `EnableExitSimulator` (return `404` when disabled).
  2. **Crypto (`backend/pkg/exitqr`):**
     - Add `VerifyExitToken(payload, secret)` (4-part `EXIT|order_id|RFC3339_UTC|sig16`, constant-time `hmac.Equal`).
     - Add signed `scan_token` helpers encoding & verifying `(order_id, store_id, idempotency_key, started_at, finish_by)` with HMAC-SHA256.
  3. **Domain, Repo & Service (`domain/`, `repository/postgres/exit_repo.go`, `service/exit_service.go`):**
     - `GET /api/v1/exit-simulator/products`: active products sorted by `barcode` → `200 { items: [{ barcode, name }] }`.
     - `POST /api/v1/exit-simulator/preview`: validate QR signature, `order_id`, `PAID`, `paid_at` UTC to the second, `carts.store_id == STORE_ID`, prior `MATCH` (`409 EXIT_ALREADY_CONFIRMED` + `confirmed_at`), and `EXIT_QR_TTL` (`410 EXIT_QR_EXPIRED`) → `200 { order_id, exit_expires_at }`. Read-only; never expose `order_items`.
     - `POST /api/v1/exit-simulator/verify` (requires `Idempotency-Key` UUID v4):
       - `action: "start"` (`{ action: "start", exit_qr_payload }`): revalidate QR, prior exit, store, and expiry → `200 { scan_token, finish_by }`. Does not write to DB.
       - `action: "finish"` (`{ action: "finish", scan_token, scanned_barcodes }`): validate token signature, key, store, paid order, and trimmed barcodes (`1..64` chars, non-empty). Inside `ExecTx` with `SELECT ... FOR UPDATE` on `orders`:
         1. Resolve `idempotency_key` *before* prior-exit or deadline checks: identical `(order_id, ordered scanned_barcodes)` returns `200` with saved `{ attempt_id, order_id, checked_at, result, comparison }`; changed input returns `409 IDEMPOTENCY_CONFLICT`.
         2. Check prior `MATCH` (`409 EXIT_ALREADY_CONFIRMED` + `confirmed_at`) and `NOW() <= finish_by` (`410 SCAN_DEADLINE_EXCEEDED`).
         3. Compare union of `order_items` and `scanned_barcodes` (`delta = scanned - expected` → `MATCH` / `MISSING` / `EXCESS` / `UNEXPECTED`; snapshot names first, then catalog names, else `null`). All rows must be `MATCH` for overall `MATCH`.
         4. Insert into `exit_scan_attempts` (`uq_exit_match_order` enforces at most one `MATCH` per order) and return `201`.
  4. **Errors & Contracts:**
     - Implement exact Phase 2 error codes in `docs/ssc-phase2.md` Section 3 (`400`/`403`/`409`/`410`/`422`/`500`/`503`) with `{ error, confirmed_at? }`.
     - Update `docs/api-contracts.json`.
  5. **Tests:** Unit tests + live Postgres `integration_test.go` covering invalid/expired QR, wrong store, unpaid order, mid-scan QR expiry before `finish_by`, deadline exceeded, concurrent `finish` races yielding 1 `MATCH`, and `200` replay after expiry.
- **Verification (DoD):**
  - `go -C backend vet ./...`
  - `go -C backend test -v -race -count=1 ./...` passes against migrated PostgreSQL 16 (zero skips in CI).

---

### Role 3 — Frontend / Expo Web (`DucPham-it`)
- **Branch:** `feat/phase2-frontend-conveyor`
- **Tasks:**
  1. **Config (`frontend/app.config.js`, `frontend/src/lib/checkout.ts`):**
     - Read `EXPO_PUBLIC_ENABLE_EXIT_SIMULATOR` (default `false`); hide copy button and `/exit-simulator` UI when disabled.
  2. **Tab A (`frontend/src/features/payment.tsx`):**
     - Add a **Copy Exit QR** button on the `PAID` receipt screen when simulator mode is enabled. Keep Phase 1 receipt storage unchanged.
  3. **Tab B (`frontend/src/app/exit-simulator.tsx` + feature modules):**
     - **W5 (Preview):** Paste `exit_qr_payload` → `POST /exit-simulator/preview`. Store validated QR + `exit_expires_at` in memory only (never persist raw QR).
     - **W6 (Virtual Conveyor):** Load `GET /exit-simulator/products`. Let shopper add/remove units to build a batch (each unit has a unique local ID, supporting duplicate products and manual barcode entry). **Start conveyor** locks the non-empty batch, calls `action: "start"`, and starts belt motion only after `200 { scan_token, finish_by }`. Record each unit ID once when crossing the fixed reader; support **unreadable item pause & reposition** (never skip unread items) and **Cancel** before submission.
     - **W7 (Finish & Crash-Safe Retry):** After last unit clears the reader, auto-enter `VERIFYING` (disable edits, cancel, restart), save `{ idempotency_key, scan_token, scanned_barcodes }` in tab B's `sessionStorage`, and send `action: "finish"`. On timeout, 5xx, or browser refresh, retry the saved request unchanged (even after QR expiry), ignore stale responses, and clear pending `sessionStorage` on definitive result / `409` / `410`.
     - **W8 (Discrepancy & Rescan):** On `MISMATCH`, block exit, display per-barcode `expected`, `scanned`, `delta`, `status`, and show **Quét lại hàng hóa** (clears belt/scan list, keeps validated QR in memory, restarts W6–W7 with a fresh UUID v4 key and no new preview; if QR expired, end session) and **Hủy phiên** (clears QR, scan list, and results back to W5).
  4. **Tests (`frontend/src/**/*.test.ts(x)`):**
     - Cover empty belt guard, duplicate identical units, unreadable item pause/retry, manual unknown barcode, `VERIFYING` UI locks, page refresh recovery after lost `MATCH`, and single gate opening.
- **Verification (DoD):**
  - `cd frontend && npm run typecheck && npm run lint && npm test` all pass.
  - Full W5–W8 works cleanly across two desktop browser tabs with one Exit QR scan.

---

### Role 4 — QA / Simulation (`DangSkywalker`)
- **Branch:** `test/phase2-exit-qa-suite`
- **Tasks:**
  1. **Harness (`tests/harness_test.go`):**
     - Reset `exit_scan_attempts` between live test runs and ensure Phase 2 env vars (`ENABLE_EXIT_SIMULATOR`, `ENABLE_DEMO_PAYMENT`, `EXIT_QR_TTL_MINUTES`, `EXIT_SCAN_MAX_SECONDS`) are wired cleanly.
  2. **Phase 2 Automated Tests (`tests/`):**
     - **Golden E2E (`W5–W8`):** `Paid A×2, B×1` → `preview` once → `start` → `finish [A, B, C]` (`201 MISMATCH`, `C` = `UNEXPECTED`, `A` = `MISSING`) → `start` → `finish [B, A, A]` (`201 MATCH`) → reuse QR (`409 EXIT_ALREADY_CONFIRMED` with `confirmed_at`).
     - **Timing & Fault-Tolerance:**
       - Start before QR expiry, finish *after* QR expiry but before `finish_by` → succeeds.
       - Finish after `finish_by` → `410 SCAN_DEADLINE_EXCEEDED`.
       - Retry `finish` with same `Idempotency-Key` + same ordered list after expiry/prior `MATCH` → `200` with identical `attempt_id`.
       - Retry `finish` with same `Idempotency-Key` + altered barcodes → `409 IDEMPOTENCY_CONFLICT`.
       - Concurrent `finish` goroutines on same order → exactly **1** `201 MATCH`, all others `409 EXIT_ALREADY_CONFIRMED`.
     - **Security & Gates:**
       - Tampered/malformed QR & unpaid order → `422` (`INVALID_EXIT_QR` / `ORDER_NOT_PAID`).
       - Wrong `store_id` → `403 STORE_MISMATCH`.
       - Routes return `404` when `ENABLE_EXIT_SIMULATOR=false` or `ENABLE_DEMO_PAYMENT=false`.
     - **DB Invariant Assertions:** Confirm `orders.status`, `orders.paid_at`, `products.stock`, and `payment_transactions` are completely unchanged before and after both `MISMATCH` and `MATCH`.
  3. **Live Browser Demo Script:** Verify and document the end-to-end 2-tab browser walkthrough (`W1–W8`) against real PostgreSQL 16 for the final presentation.
- **Verification (DoD):**
  - `QA_REQUIRE_LIVE=1 go -C tests test -v -race -count=1 ./...` passes 100% against the live Go backend + PostgreSQL 16.
