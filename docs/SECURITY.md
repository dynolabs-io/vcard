# Security

> 📐 PERMANENT canon. Threat model, identity model, and secrets policy for dynolabs-io/vcard. Generic OpenOva platform security (zero-trust, SPIFFE/SPIRE, vault → ESO → ephemeral) lives in user-global; this doc is repo-specific.

## Identity

| Provider | What we trust | How we verify |
|---|---|---|
| **Apple Sign-In** (primary on iOS) | The `identityToken` JWS shipped by the SIWA system framework | `api/services/vcard-api/auth/apple.go` — server fetches Apple's JWKS, verifies the JWS, checks `aud == APPLE_BUNDLE_ID` and the `sub` claim. Email may be a relay address (per Apple); accepted. |
| **LinkedIn OAuth** (secondary) | An assertion signed by `linkedin-oauth` after the server-side code exchange | `linkedin-oauth` returns `{profile, assertion}` to the app; the app posts only the assertion to `vcard-api /v1/auth/linkedin`, which checks its HMAC and 5-minute expiry (`api/shared/assertion`). Identity fields sent by the app are ignored. The key is derived from `VCARD_HMAC_SECRET`, so both services must mount the `vcard-hmac` secret. |

After either path succeeds, `vcard-api` issues its own HS256 JWT (`SessionClaims` in `api/services/vcard-api/auth/apple.go:51`) signed with `VCARD_HMAC_SECRET` (32-byte hex secret, K8s secret `vcard-hmac`). All `/v1/*` endpoints that require auth (`/users/me`, `/cards*`, `/scans*`, `/leads*`, `/cards/claim`, `/enrich/linkedin`) use the same `Authorization: Bearer …` header.

When `VCARD_HMAC_SECRET` is unset the pod boots with an ephemeral 32-byte random secret + a `slog.Warn` that sessions will invalidate on restart. Production must set it.

## Secrets — what's in the cluster

All under ns `dynolabs` on the contabo-mkt cluster. Source-of-truth for refs is each `Deployment` manifest in `openova-private/clusters/contabo-mkt/apps/dynolabs/`.

| Secret | Consumed by | Purpose | Provisioned? |
|---|---|---|---|
| `vcard-hmac` | `vcard-api` env `VCARD_HMAC_SECRET` | HS256 session-token signing | Yes |
| `vcard-postgres-app` (CNPG-issued) | `vcard-api` env `DATABASE_URL` | PG connection string | Yes (CNPG-managed) |
| `iogrid-proxy-creds` | `vcard-api` env `IOGRID_API_KEY` / `IOGRID_WORKSPACE` / `IOGRID_PROXY_URL` | iogrid customer auth for LinkedIn-vanity enrichment | Yes (minted 2026-05-21). Canonical empty-shape lives in-tree at `api/deploy/iogrid-proxy-creds.example.yaml` (PR #3, 2026-05-22) — committed with empty values so the shape is discoverable without leaking real keys |
| `minio-root-credentials` | `photo-cdn` env `S3_*` | MinIO root creds for the `vcard-photos` bucket | Yes (MinIO StatefulSet) |
| `ghcr-pull` | every `Deployment` `imagePullSecrets` | Pull `ghcr.io/dynolabs-io/vcard/api/*` images | Yes |
| **`pass-signer-cert`** (or equivalent) | `pass-signer` | Apple Pass Type ID `.p12` + key + WWDR cert | **NO — operator action** (see [`STATUS.md`](STATUS.md)) |
| **`linkedin-oauth-app`** (or equivalent) | `linkedin-oauth` env `LINKEDIN_CLIENT_ID` / `LINKEDIN_CLIENT_SECRET` | Production OAuth app credentials | **NO — operator action** |
| **`google-wallet-issuer`** | `pass-signer` | Google Wallet issuer ID + service-account JSON | **NO — operator action** |

Until the three pending secrets land, their owning surfaces operate in **stub mode**: `linkedin-oauth` returns `503 {"error":"stub-mode: LinkedIn OAuth app not yet configured"}` from `/oauth/linkedin/authorize`; `pass-signer` returns a stub `.pkpass` or 503.

## Secret operational rules

- **Never commit secret material.** `.gitignore` blocks `*.p12` / `*.p8` / `.env*` (verify before any `git add -A`).
- **Never log secret values.** Logs use redacted forms: `email_domain` (not full email), `redactVanity()` (first-3 + `***`), `hasVanity` (boolean, not the value). The `linkedin-oauth` `rawKeys` log line is the only place that surfaces field-presence — never the field values themselves.
- **Rotation: iogrid API key**. To rotate, mint a new one and `UPDATE api_key SET revoked_at=now() WHERE id='<old-id>'` in the iogrid `billing` DB. See [`RUNBOOKS.md`](RUNBOOKS.md) "Mint a fresh iogrid API key".
- **Rotation: session HMAC**. Rotating `VCARD_HMAC_SECRET` invalidates every active session. Coordinate with a release window.

## Photo CDN — uploads and serving

`photo-cdn` (`api/services/photo-cdn/main.go`) auto-creates the `vcard-photos` bucket on first request if missing. Uploads go through the service (`PutObject`); reads stream from the service too (`GetObject`). There's no client-side presigned upload URL today — every byte transits via vcard-api. This is intentional for Phase 0 (one round-trip simpler; bucket is invisible to the public). If/when we expose presigned uploads in the future, file an ADR.

## Threat surface — quick map

| Surface | Threat | Mitigation |
|---|---|---|
| `POST /v1/auth/linkedin` | Forged identity | Signed assertion required (see Identity). |
| `GET /oauth/linkedin/result` | Someone starts a sign-in, sends the link to a victim, and collects the result | The result needs a one-time `code` that travels only in the redirect to the app; redirects are limited to `dynolabs-vcard://oauth/linkedin`. |
| `PATCH` / `DELETE /v1/cards/{id}`, `POST /v1/cards/claim` | Changing someone else's card | A claimed card belongs to its user (`Bearer` session). An unclaimed card belongs to the device that made it (`X-Device-Id`, never returned to other callers). Enforced in the SQL statement itself (`cards/access.go`). |
| `POST /v1/enrich/linkedin` | Vanity-scrape abuse | Auth required (`Bearer` session token); rate-limit not yet wired (Phase 1). |
| Anyone with a profile slug | Lead leakage via `GET /c/<slug>` | Lead-form submissions land in `leads` table scoped to the card owner; `scan_events` (page views) is anonymous low-cardinality (city/country/ua_family only). |
| Photo upload / delete | Replacing someone else's photo; malicious payloads | `photo-cdn` asks `vcard-api /v1/c/{slug}/access` whether the caller owns the card, and refuses if it cannot ask. Size cap + content sniff; bucket is private. |
| Card image URLs | Owner points `photoUrl` at an in-cluster address | `pass-signer` fetches images over https from public addresses only (`fetch.go`). |
| `POST /v1/internal/scan-events` | Inflated reach numbers | Refused when the request came through the ingress. |
| Wallet web-service | Forged registrations | Needs `WALLET_WEBSERVICE_TOKEN`; closed while that is unset. Issuing a pass (`GET /pass/apple`) is public by design: it holds the same data as the public profile. |

## Audit + GDPR posture

- `users` table holds `name` + `email` + `linkedin_sub` / `apple_sub` + `linkedin_vanity`. `DELETE /v1/users/me` (Account tab → Delete account) erases the user, their cards and images, and the leads and reach numbers for those cards. Not yet done: revoking the Sign in with Apple token at Apple, which needs a Sign in with Apple key. If storage is down, images can remain; the log line is `photo cleanup failed`.
- `leads` is the only place we hold a contact form's `from_name` / `from_email` / `from_phone` for someone NOT signed into Dynolabs — visible only to the target card's owner; retention policy not yet codified.
- We do NOT log raw OIDC userinfo bodies; only key-presence + raw-key-list (see `linkedin-oauth/main.go:285` `linkedin userinfo decoded`).
