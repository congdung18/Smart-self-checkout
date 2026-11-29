# Smart Self-Checkout (Phase 1: Smart Shopping) — System Specification

> **Architecture**: Centralized Client-Server (Shopper Mobile App + Cloud Backend)  
> **Tech Stack**: Go (Backend) | React Native + Expo (Mobile Frontend) | PostgreSQL 16 (Database)  
> **Base Path**: `/api/v1` | **Format**: `application/json` | **Currency**: Integer `VND`

---

## 1. Core Workflows

```mermaid
flowchart TD
    W1["1. Scan & Add\nClient scans barcode -> POST /carts/:id/items\nServer looks up product, recalculates total, returns Cart JSON"]
    W2["2. Remove / Update\nClient removes or edits qty -> DELETE or PATCH /carts/:id/items/:barcode\nServer updates cart, recalculates total, returns Cart JSON"]
    W3["3. VietQR Payment & Exit QR\nPOST /orders/checkout -> PENDING order (5m TTL, NO stock lock)\nBank Webhook -> PAID, decrements stock, issues Exit QR"]
    W4["4. Timeout / Abandonment\nClient hangs or leaves -> 5m TTL expires (Lazy check -> EXPIRED)\nStock was never locked, zero inventory corruption"]

    W1 --> W2 --> W3
    W3 -.->|"If unpaid after 5 mins"| W4
```

### Workflow 1: Scan & Add to Cart
1. Shopper opens the mobile app and calls `POST /carts` to start an active session (`cart_id`).
2. Shopper scans a product barcode with the phone camera.
3. App sends `POST /carts/{cart_id}/items` with `{ barcode, quantity: 1 }`.
4. Server looks up the product, adds/increments it in `cart_items`, recalculates `total_amount`, and returns the updated Cart JSON (or `404` if not found).
5. App renders the item, price, and running total with audio/haptic feedback.

### Workflow 2: Remove or Update Item
1. Shopper taps **Remove** or **`+` / `-`** on an item in the cart.
2. App calls `DELETE /carts/{cart_id}/items/{barcode}` (or `PATCH` with `{ quantity }`).
3. Server updates `cart_items`, recalculates `total_amount`, and returns the updated Cart JSON.
4. App re-renders the updated cart.

### Workflow 3: VietQR Payment, Bank Callback & Exit QR
1. Shopper taps **Pay** $\rightarrow$ App sends `POST /orders/checkout` (`Idempotency-Key` header + `{ cart_id }`).
2. Server creates an `orders` record in `PENDING` status with `expires_at = NOW() + 5 minutes` (**stock is NOT locked or decremented**), generates the VietQR image URL & banking deep link, and returns the Order JSON.
3. App displays the VietQR / **Open Bank App** button and polls `GET /orders/{order_id}/status` every 2 seconds.
4. Shopper confirms payment in their banking app $\rightarrow$ Payment gateway sends `POST /webhooks/payment` (signed with `X-Signature`).
5. Server verifies the HMAC signature, atomically marks the order `PAID`, **decrements `products.stock`**, and generates `exit_qr_payload`.
6. Next poll returns `PAID` + `receipt.exit_qr_payload` $\rightarrow$ App renders the **Payment Successful** screen with the Exit QR. *(Dev demo bypass: `POST /orders/{order_id}/pay`).*

### Workflow 4: Client Timeout / Abandonment (TTL Expiration)
1. If the shopper closes the app or does not pay within 5 minutes:
2. On the next `GET /orders/{order_id}/status` (lazy expiration check: `NOW() > expires_at`) or cleanup sweep, the server marks the order `EXPIRED`.
3. Because `products.stock` was never locked during `PENDING`, physical store inventory remains 100% accurate for other shoppers.
4. App renders *"Payment session expired. Return to cart to retry."*
*(Optional explicit abandonment: `DELETE /carts/{cart_id}` or `POST /orders/{order_id}/cancel`.)*

---

## 2. Database Schema (PostgreSQL)

```sql
CREATE TYPE order_status AS ENUM ('PENDING', 'PAID', 'EXPIRED', 'CANCELLED');

CREATE TABLE categories (
    id   SERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL UNIQUE            -- e.g. 'Beverages', 'Snacks'
);

CREATE TABLE products (
    barcode     VARCHAR(64) PRIMARY KEY,
    category_id INT REFERENCES categories(id) ON DELETE SET NULL,
    name        VARCHAR(255) NOT NULL,
    price       INT NOT NULL CHECK (price >= 0),  -- Integer VND
    stock       INT NOT NULL DEFAULT 0,           -- Allowed < 0 on physical sale
    image_url   TEXT,
    is_active   BOOLEAN NOT NULL DEFAULT TRUE
);

CREATE TABLE carts (
    id         VARCHAR(64) PRIMARY KEY,           -- e.g. CRT-9f8e7d6c
    store_id   VARCHAR(32) NOT NULL,
    status     VARCHAR(16) NOT NULL DEFAULT 'ACTIVE', -- ACTIVE | ABANDONED | CHECKED_OUT
    created_at TIMESTAMPTZ DEFAULT NOW()
);

CREATE TABLE cart_items (
    cart_id  VARCHAR(64) REFERENCES carts(id) ON DELETE CASCADE,
    barcode  VARCHAR(64) REFERENCES products(barcode),
    quantity INT NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (cart_id, barcode)
);

CREATE TABLE orders (
    id           VARCHAR(64) PRIMARY KEY,         -- e.g. ORD-20261127-001
    cart_id      VARCHAR(64) REFERENCES carts(id),
    total_amount INT NOT NULL CHECK (total_amount >= 0),
    status       order_status NOT NULL DEFAULT 'PENDING',
    created_at   TIMESTAMPTZ DEFAULT NOW(),
    paid_at      TIMESTAMPTZ,
    expires_at   TIMESTAMPTZ NOT NULL             -- created_at + 5 minutes
);

CREATE TABLE order_items (
    id           SERIAL PRIMARY KEY,
    order_id     VARCHAR(64) REFERENCES orders(id) ON DELETE CASCADE,
    barcode      VARCHAR(64) REFERENCES products(barcode),
    product_name VARCHAR(255) NOT NULL,           -- Frozen snapshot at purchase
    unit_price   INT NOT NULL,                    -- Frozen snapshot at purchase
    quantity     INT NOT NULL CHECK (quantity > 0),
    subtotal     INT NOT NULL
);

CREATE TABLE payment_transactions (
    id             VARCHAR(64) PRIMARY KEY,
    order_id       VARCHAR(64) REFERENCES orders(id),
    provider       VARCHAR(32) NOT NULL DEFAULT 'VIETQR',
    amount         INT NOT NULL,
    reference_memo VARCHAR(64) NOT NULL,
    status         VARCHAR(16) NOT NULL,          -- SUCCESS | FAILED
    created_at     TIMESTAMPTZ DEFAULT NOW()
);

CREATE INDEX idx_products_category_id ON products(category_id);
CREATE INDEX idx_orders_status ON orders(status);
CREATE INDEX idx_order_items_order_id ON order_items(order_id);
```

---

## 3. REST API Contracts (`/api/v1`)

### Shopper Endpoints (Public)

| Method & Path | Request | Response | Notes |
| :--- | :--- | :--- | :--- |
| `POST /carts` | `{ "store_id" }` | `201`: `{ cart_id, items: [], total_amount: 0 }` | Starts shopping session |
| `POST /carts/{id}/items` | `{ "barcode", "quantity" }` | `200`: `{ cart_id, items, total_amount }` | `404` if barcode unknown |
| `PATCH /carts/{id}/items/{barcode}` | `{ "quantity" }` | `200`: `{ cart_id, items, total_amount }` | Updates quantity |
| `DELETE /carts/{id}/items/{barcode}` | — | `200`: `{ cart_id, items, total_amount }` | Removes item from cart |
| `DELETE /carts/{id}` | — | `200`: `{ status: "ABANDONED" }` | *(Optional)* Explicit cart abandon |
| `POST /orders/checkout` | `{ "cart_id" }` *(+ `Idempotency-Key`)* | `201`: `{ order_id, status: "PENDING", total_amount, vietqr: { qr_url, deep_link }, expires_at }` | Creates order; **no stock lock** |
| `GET /orders/{id}/status` | — | `200`: `{ order_id, status: "PENDING" \| "PAID" \| "EXPIRED", receipt?: { exit_qr_payload } }` | Polled every 2s; lazy TTL check |
| `POST /orders/{id}/cancel` | — | `200`: `{ order_id, status: "CANCELLED" }` | *(Optional)* Explicit payment cancel |
| `POST /orders/{id}/pay` | `{ "provider": "SIMULATED" }` | `200`: Same as `PAID` status response | Classroom demo bypass |

### Payment Gateway Webhook

| Method & Path | Auth / Header | Request | Response / Action |
| :--- | :--- | :--- | :--- |
| `POST /webhooks/payment` | `X-Signature` (HMAC) | `{ order_id, amount, transaction_id }` | Marks `PAID`, **decrements `products.stock`**, issues Exit QR |

---

## 4. Core Business Rules

1. **No Stock Lock on `PENDING`**: Stock only decrements when `PAID` is confirmed; physical possession prevents false blocking.
2. **Server-Authoritative Pricing**: Client never sends prices; all totals are computed server-side in integer `VND`.
3. **Immutable Purchase Snapshots**: `order_items` freezes `product_name` and `unit_price` at checkout.
4. **Idempotent Webhooks**: Duplicate bank callbacks never decrement stock twice.

---

## 5. Team Roles & Responsibilities (4-Person Split)

To enable parallel development with clear Git attribution and zero merge conflicts, Phase 1 is divided into **4 independent roles**:

| Role | Primary Ownership | Core Responsibilities | Definition of Done (DoD) |
| :--- | :--- | :--- | :--- |
| **1. Platform / DevOps** | Infra, Database & CI/CD | • Configure `compose.yaml` (PostgreSQL 16 + healthcheck) and `.env.example` (no hardcoded secrets).<br>• Implement SQL migrations for the 7 Phase 1 tables and `seed.sql` (sample Vietnamese products & barcodes).<br>• Set up GitHub Actions `ci.yml` (lint, type-check, test runner) and staging deployment. | `docker compose up` boots a seeded database in one command; CI runs automatically on every PR. |
| **2. Backend** | Core API & Business Logic | • Implement `/carts/*` endpoints (`POST /carts`, `POST/PATCH/DELETE /carts/{id}/items`).<br>• Implement `POST /orders/checkout` with `Idempotency-Key`, 5-min `expires_at`, and VietQR payload/deep-link generation.<br>• Implement `GET /orders/{id}/status` (lazy TTL expiry) and `POST /webhooks/payment` (HMAC verification, idempotent stock decrement, Exit QR generation). | All REST endpoints match Section 3 contracts; zero hardcoded config; server calculates all VND totals atomically. |
| **3. Frontend (Mobile)** | Shopper Mobile App / PWA | • Build mobile-first portrait UI (`375px–430px`) with camera barcode scanner (`@zxing/browser` / `html5-qrcode`) and 500ms scan debounce.<br>• Implement audio/haptic scan feedback and Cart UI (add, edit qty, remove, abandon).<br>• Implement Payment screen (VietQR + Bank Deep Link + 2s status polling) and Exit QR receipt / TTL expired screens. | Shopper can scan an item, manage cart, trigger VietQR payment, and view the Exit QR or timeout state end-to-end on mobile. |
| **4. QA / Test & Simulation** | Verification & Demo Harness | • Write API integration tests covering all 4 workflows (`404` unknown barcode, cart recalculation, idempotent duplicate webhooks, 5-min TTL expiry).<br>• Write E2E smoke tests for the golden checkout path.<br>• Build/verify the demo payment simulation flow (`POST /orders/{id}/pay`) and mock webhook test scripts for reliable presentations. | Automated test suite verifies all Phase 1 workflows and edge cases in CI; demo simulation works reliably offline/on campus Wi-Fi. |

---

## 6. Tech Stack & Testing Strategy

| Layer | Locked Technology & Libraries | Purpose |
| :--- | :--- | :--- |
| **Backend Server** | **Go (Golang)** (`go-chi/chi`, `jackc/pgx/v5`, `sqlc`, `goose`, `godotenv`, `caarlos0/env`, `log/slog`) | High-concurrency REST API, type-safe SQL via `sqlc`, atomic PostgreSQL transactions, offline VietQR payload generator, HMAC webhook verification. |
| **Mobile Frontend** | **React Native + Expo (TypeScript)** (`expo-router`, `expo-camera`, `react-native-qrcode-svg`, `expo-haptics`, `expo-av`, `expo-linking`, `zustand`, `AsyncStorage`, `NativeWind`) | Cross-platform iOS/Android app with native barcode scanning, audio/haptic feedback, persistent cart state, banking deep links, and Exit QR receipt. |
| **Database** | **PostgreSQL 16** (`postgres:16-alpine`) | ACID transactions, normalized Phase 1 schema, indexed barcode & order lookups. |
| **Infra & Tooling** | **Docker Compose**, **`cloudflared`**, **GitHub Actions** | One-command local DB, free HTTPS tunneling for real-phone testing, and automated CI checks (`golangci-lint`, `go test`, `jest`). |
| **Backend Testing** | **Go `testing` + `testify` + `net/http/httptest`** | Unit tests (VietQR math, VND totals) & API integration tests against PostgreSQL 16 in CI. |
| **Frontend Testing** | **Jest + `@testing-library/react-native`** | Component & cart state unit tests, scanner debounce & error handling tests. |
| **E2E / Flow Testing** | **Go `httptest` E2E Suite** (CI) + **Maestro** (Mobile UI) | Automated end-to-end verification of the 4 Phase 1 workflows (Scan $\rightarrow$ Checkout $\rightarrow$ Mock Pay $\rightarrow$ Exit QR). |
