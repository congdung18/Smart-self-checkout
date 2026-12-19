# Smart Self-Checkout

An open-source self-checkout system designed to streamline and accelerate in-store shopping by enabling customers to pay for all their purchases directly without waiting in line.

> This project is developed by a group of students at **VNU-HCMUS** (VNUHCM - University of Science) for the **Introduction to Software Engineering** course.

---

## Features & Evaluation

### Strengths
- **Barcode Reader**: Fast and seamless product identification via barcode scanning.
- **Payment Integration**: Convenient digital and multi-channel payment processing.
- **Personal Customization**: Tailored user checkout experiences and flexible options.

### Limitations & Challenges
- **No Physical Verification**: Absence of in-person verification or staff auditing at exit.
- **Shrinkage Risk**: Susceptible to shoplifting, missed scans, or partial payments by dishonest clients.

---

## Repository Rules & Governance

### GitHub Branch Protection Rules (`main`)
The `main` branch is protected by repository rulesets (`Protect main branch (Team)`):
- **No Direct Pushes**: Direct pushes to `main` are disabled; all changes must arrive via Pull Requests.
- **Pull Request Requirements**:
  - Requires at least **1 approving review** before merging.
  - **Dismiss stale reviews**: New commits automatically invalidate previous approvals.
  - **Require conversation resolution**: All review comments and discussions must be resolved prior to merge.
  - **Require extra approval** for unattributed changes.
- **Require Linear History**: Merge commits that violate linear progression or non-fast-forward pushes are blocked.
- **Block Force Pushing & Deletion**: Branch deletion and `--force` pushes are strictly prohibited for all users without bypass.

---

## Agentic Workflow & Guidelines

- **AI Agent Guidelines**: Detailed development standards, safety principles, and commit message conventions for AI agents (AGY, Codex, etc.) are documented in [AGENTS.md](AGENTS.md).
- **Automated AI Review Workflow**: CI automation located in [.github/workflows/ai-pr-review.yml](.github/workflows/ai-pr-review.yml) reviews incoming Pull Requests using Google Gemini.
  - **Opt-in Trigger**: To conserve API tokens, automated reviews only run when `[ai-review]` is included in the PR title or description (or when the `ai-review` label is applied).
  - **Summary & Walkthrough**: When triggered, the agent generates an approval verdict, a high-level PR summary, a file-by-file changes walkthrough, and recommendations evaluated against [AGENTS.md](AGENTS.md).


---

## Quick Start (Local Development)

1. **Configure Environment**:
   ```bash
   cp .env.example .env
   # Set DB_PASSWORD, DATABASE_URL, and test secrets in .env
   ```

2. **Start PostgreSQL 16** *(auto-runs schema & seed data)*:
   ```bash
   docker compose up -d
   ```

3. **Run the Go API**:
   Set `DATABASE_URL`, `VIETQR_BANK_ID`, `VIETQR_ACCOUNT_NO`, `VIETQR_ACCOUNT_NAME`, and distinct signing secrets (`WEBHOOK_HMAC_SECRET` and `EXIT_QR_SIGNING_SECRET`) in the root `.env`. For local demo/testing, set `ENABLE_DEMO_PAYMENT=true` and `ENABLE_EXIT_SIMULATOR=true` (both default to `false` and return `404` when off; Phase 2 also supports `EXIT_QR_TTL_MINUTES`, `EXIT_SCAN_MAX_SECONDS`, `EXIT_TX_TIMEOUT_SECONDS`, and `EXIT_MAX_SCAN_ITEMS`). Then run:
   ```bash
   go -C backend run ./cmd/api
   ```

   For an existing PostgreSQL volume, apply any missing SQL files in `infra/migrations/` (`001`–`004`) in order. Docker runs initialization scripts only when creating a new volume.

4. **Expose Local Go API for Real-Phone Testing (Expo Go)**:
   ```bash
   # Keep the Go API running in another terminal, then expose port 8080:
   cloudflared tunnel --url http://localhost:8080
   ```

   Copy the generated `https://...trycloudflare.com` URL and set `EXPO_PUBLIC_API_URL` in the root `.env` to that URL followed by `/api/v1` (for example, `https://<tunnel-host>/api/v1`). The Expo app reads configuration from the root `.env`, not `frontend/.env.local`. Check the tunnel with `https://<tunnel-host>/health`, then restart Expo so it loads the updated setting. If the quick-tunnel URL changes, update `.env` and restart Expo again.

   Cloudflare exposes only the API. If the phone is on a different network, start Expo/Metro with `cd frontend && npm start -- --tunnel` in a separate terminal as well. If testing the web app, add its exact origin to `CORS_ORIGINS` in the root `.env` and restart the API; native Expo Go does not use CORS. Use this public tunnel only with development/demo data.
