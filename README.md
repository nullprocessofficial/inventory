<div align="center">

# AssetFlow — White-Label IT Asset & Inventory Lifecycle Tracker

**Fast, self-hosted IT hardware and accessory management built with Go, SQLite, and HTMX.**  
Zero per-seat SaaS fees. Instant live company rebranding. Single static binary or hardened Docker container.

[![Go Version](https://img.shields.io/badge/Go-1.23-00ADD8?style=flat-square&logo=go&logoColor=white)](https://go.dev/)
[![SQLite](https://img.shields.io/badge/SQLite-Pure_Go_(Zero_CGO)-003B57?style=flat-square&logo=sqlite&logoColor=white)](https://pkg.go.dev/modernc.org/sqlite)
[![Docker](https://img.shields.io/badge/Docker-Hardened_Alpine-2496ED?style=flat-square&logo=docker&logoColor=white)](./Dockerfile)
[![License: MIT](https://img.shields.io/badge/License-MIT-10B981?style=flat-square)](./LICENSE)

</div>

---

## Overview

**AssetFlow** gives IT teams complete ownership of serialized hardware, bulk accessories, audit trails, and database backups without external database servers or per-user SaaS licensing. It compiles into a **single statically-linked Go binary** with embedded templates, static assets, and a pure-Go SQLite engine (`modernc.org/sqlite` in `WAL` mode).

---

## Quick Start

Run the full application locally with Docker Compose:

```bash
docker compose up --build
```

By default, `docker-compose.yml` starts with `DEMO_MODE=true` on port `8080`. Open **[http://localhost:8080](http://localhost:8080)** to explore sample hardware, low-stock alerts, employee records, and one-click demo logins (`admin@demo.local`, `staff@demo.local`, `viewer@demo.local`).

### Run Directly with Go

```bash
go run ./cmd/server
```

When running the binary directly without Docker, `DEMO_MODE` defaults to `false`, creating a private `admin@localhost` bootstrap account on first launch (printed to stdout).

---

## Core Features

### 1. Instant White-Label Branding (`/admin/settings`)
Rebrand the portal live from the Admin UI with no code changes or container rebuilds:
- **Logo Upload + Auto Color Detection**: Upload a `PNG`, `JPG`, `WebP`, or `GIF` logo (up to 2 MB) and automatically extract its dominant brand color (skipping transparent, white, black, and neutral pixels), or fine-tune with the color picker and curated presets.
- **Adaptive Dark Glass Theme**: Automatically computes hover shades, accessible light tints, and contrast-safe button text (`#0F172A` vs `#FFFFFF`) across buttons, navigation, badges, and status indicators.
- **Consistent Touchpoints**: Applies immediately to the **Login Screen**, **Sidebar**, **Browser Titles**, **Asset Tag Hints**, **Printable QR Labels**, **CSV Export Headers**, and **2FA Authenticator Issuer**.
- **Portable Storage**: Uploaded logos and overrides live in SQLite (`brand_settings`) and can be reset back to `.env` or built-in defaults at any time.

### 2. Serialized Hardware Lifecycle (`/assets`, `/checkout`, `/checkin`)
- Track **Laptops, Desktops, Monitors, RFID / Access Cards, and Other Hardware** with **immutable serial numbers** and append-only **rename history**.
- **Checkout & Check-In Workflows**: Record condition notes and multi-angle photos (compressed client-side to WebP before upload, with a 30 MB upload cap).
- **Atomic Replace / Swap**: Swap a faulty or damaged device with an in-stock spare in one step—updating the old unit's status (`In Repair`, `In Stock`, `Retired`, or `Lost`) and cross-linking both timelines.
- **QR Code Asset Tags & Print Labels**: Built-in PNG QR generation (`/assets/{id}/qr.png`) and print-ready labels (`/assets/{id}/print`) stamped with your logo, asset tag, assignee, and location.

### 3. Bulk Stock & Accessories (`/stock`)
- Manage quantity-tracked accessories (chargers, mice, keyboards, cables, adapters, keyfobs) with configurable **low-stock threshold alerts** on `/dashboard`.
- Issue items individually or in batches, process returns (`Good/Returned`, `Damaged/Faulty`, `Lost/Missing`), adjust stock counts, and track available vs. checked-out vs. written-off quantities.

### 4. Employee Directory & Universal Search (`/employees`, `/`)
- Instant keyboard-shortcut search (`/`) across hardware serial numbers, display tags, stock items, and employees.
- **Employee Profiles** (`/users/profile`) showing currently assigned hardware, historical hardware with past names, currently held accessories, and movement logs.

### 5. Security, Audit & Exports (`/admin/users`, `/admin/audit`, `/admin/export`)
- **Role-Based Access Control**: Server-side enforcement for `admin`, `staff`, and `viewer` roles.
- **Hardening**: Bcrypt password hashing (`cost=12`), per-IP/email login & 2FA rate limiting, CSRF protection on all state-changing requests, session invalidation on password/role changes, and **TOTP Two-Factor Authentication** (`/auth/totp/setup`).
- **Audit & Compliance**: Immutable asset event logs, login audit logs (IP, User-Agent, success/failure), and an **Admin Export Center** supporting formula-injection-safe UTF-8 CSVs, full 7-CSV ZIP bundles, and live WAL-safe SQLite `.db` snapshots (`VACUUM INTO`).

---

## Production Deployment (Reverse Proxy)

AssetFlow is designed to run behind any HTTPS-terminating reverse proxy (such as Nginx, Traefik, or an edge load balancer).

### 1. Create Environment Config

```bash
cp .env.example .env
```

Edit `.env` for production:

```env
APP_BASE_URL=https://assets.example.com
TRUST_PROXY=true
DEMO_MODE=false
SEED_SAMPLE_DATA=false
```

> **Note**: Create a `docker-compose.override.yml` (ignored by Git) if you want custom host bindings, proxy networks, or extra labels without modifying `docker-compose.yml`.

### 2. Reverse Proxy Settings

Configure your reverse proxy to forward HTTPS traffic to `127.0.0.1:8080` (or the container's port `8080`):
- Forward `X-Real-IP` (or `X-Forwarded-For`) and `X-Forwarded-Proto` when `TRUST_PROXY=true` so login rate limiting and audit logs capture real client IPs.
- Set the maximum request body size to at least `35MB` to accommodate the `30MB` photo upload limit plus multipart form overhead.
- Health check endpoint: `GET /healthz` returns `200 OK` (`{"status":"ok"}`).

### 3. Build & Start

```bash
docker compose up -d --build
```

Retrieve the auto-generated first-run admin password from container logs:

```bash
docker compose logs app | grep -A 8 "FIRST-RUN BOOTSTRAP"
```

Sign in at your configured domain as `admin@localhost`, change your password immediately, enable TOTP 2FA at `/auth/totp/setup`, and customize your company branding at `/admin/settings`.

### 4. Backups

SQLite data lives in the `db_data` volume (`/data/inventory.db`) and condition photos live in `photos_data` (`/photos`). You can download a consistent live `.db` snapshot anytime from `/admin/export` (`GET /admin/export/db`) alongside scheduled volume backups.

---

## Architecture & Container Hardening

| Measure | Implementation |
|---|---|
| **Immutable Root FS** | `read_only: true` with `/tmp` mounted `noexec,nosuid` |
| **Dropped Capabilities** | `cap_drop: [ALL]` and `no-new-privileges:true` |
| **Non-Root Runtime** | Runs as `inventory` user (`UID/GID 1000`) |
| **Pure-Go SQLite** | `modernc.org/sqlite` (`CGO_ENABLED=0`, zero C dependencies) |
| **Health Endpoint** | `GET /healthz` wired into Docker `HEALTHCHECK` |

---

## Configuration Reference

| Variable | Default | Purpose |
|---|---|---|
| `APP_PORT` | `8080` | Host port mapped by `docker-compose.yml` |
| `APP_ADDR` | `0.0.0.0:8080` | Internal HTTP listen address |
| `APP_BASE_URL` | `http://localhost:8080` | Public base URL embedded in generated QR codes |
| `TRUST_PROXY` | `false` *(Compose)* / `true` *(binary)* | Trust `X-Real-IP` / `X-Forwarded-For` headers from a reverse proxy |
| `DB_PATH` | `/data/inventory.db` *(Compose)* / `./data/inventory.db` *(binary)* | SQLite database file path |
| `PHOTOS_DIR` | `/photos` *(Compose)* / `./photos` *(binary)* | Directory for uploaded condition photos |
| `DEMO_MODE` | `true` *(Compose)* / `false` *(binary)* | Enables demo accounts, quick-fill login, and `/admin/demo/reset` |
| `SEED_SAMPLE_DATA` | `false` | Seeds sample assets/accessories on an empty DB when `DEMO_MODE=false` |
| `BRAND_NAME` | `Apex Tech` | Default company name (overridden by Admin UI) |
| `BRAND_SUBTITLE` | `IT ASSET MANAGEMENT` | Default subtitle/sector tagline |
| `BRAND_APP_TITLE` | `AssetFlow` | Default browser title, print label, and TOTP issuer label |
| `BRAND_COLOR` | `#2563EB` | Default primary brand hex color |
| `BRAND_TAG_PREFIX` | `AST` | Default asset tag prefix hint |
| `BRAND_SUPPORT_NOTE` | `Unauthorized access is prohibited and audited.` | Default login screen footer note |
| `BRAND_LOGO_PATH` | *(unset)* | Optional path to a default logo image inside the container |

---

## Development & Tests

Run the full test suite (database lifecycle, migrations, branding and color extraction, CSV/ZIP/SQLite export safety, and RBAC/security handler tests):

```bash
go test -v ./...
```
