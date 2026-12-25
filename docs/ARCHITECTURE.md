# Architecture

> 📐 PERMANENT canon. How dynolabs-io/vcard is shaped end-to-end: mobile app, backend microservices, deploy path, data stores. Generic OpenOva platform principles live in user-global; this doc is repo-specific.

## Shape at 10,000 ft

```
TestFlight (iOS) ──► Expo Router app  ──HTTPS──►  api.dynolabs.io
                     (offline-first)              │
                                                  ├── vcard-api      (cards CRUD + slug + enrichment proxy)
                                                  ├── pass-signer    (Apple .pkpass + Google Wallet JWT)
                                                  ├── photo-cdn      (photo storage over S3)
                                                  ├── linkedin-oauth (server-side OIDC + /v2/userinfo)
                                                  └── web-profile    (SSR public profile pages)
                                                  │
                                              CNPG Postgres (vcard-postgres) + SeaweedFS
                                                  │
                                              Flux reconciles from the private
                                              deployment repository
```

Polyglot monorepo: the Expo/RN mobile app at the repo root, the Go backend microservices under `api/`. Subtree-merged 2026-05-21 from the now-archived `dynolabs-io/api` repo (commit `29b944d`; rationale in [`adr/0001-subtree-merge-api.md`](adr/0001-subtree-merge-api.md)).

## Mobile (Expo / React Native)

| Concern | Path |
|---|---|
| Expo Router screens | `app/` |
| Tab bar (Cards / Scan / Me) | `app/(tabs)/_layout.tsx` |
| Card list | `app/(tabs)/index.tsx` |
| QR scanner (`expo-camera`) | `app/(tabs)/scan.tsx` |
| Settings + connected accounts | `app/(tabs)/me.tsx` |
| Card detail + QR | `app/card/[id].tsx` |
| New-card form | `app/card/new.tsx` |
| Centralised URLs (DO NOT hardcode) | `lib/config.ts` |
| MMKV-backed offline storage | `lib/storage.ts` |
| vCard 3.0 serializer | `lib/vcard.ts` |
| Typed API client | `lib/api.ts` |
| Card / Social / template types | `lib/types.ts` |
| Shared UI components | `components/` |
| Maestro E2E flows | `.maestro/` |
| EAS build config | `eas.json`, `app.json` |

Stack: Expo SDK 54 + React Native 0.81 + TypeScript + expo-router (file-based, typed routes) + `react-native-mmkv` (offline) + `react-native-qrcode-svg` (QR render) + `expo-camera` (QR scan). Bundle ID `io.dynolabs.vcard` on iOS + Android. Apple Developer Team `77GHJHUGD4`.

## Backend (Go microservices)

All under `api/services/`, aggregated via `api/go.work`, built as distroless static binaries.

| Service | Role | Notable endpoints |
|---|---|---|
| `vcard-api` | Cards CRUD + slug resolution + auth + LinkedIn-via-iogrid enrichment | `POST /v1/auth/apple`, `POST /v1/auth/linkedin`, `GET`/`DELETE /v1/users/me`, `POST /v1/cards`, `POST /v1/enrich/linkedin`, `POST /v1/cards/claim`, `GET /healthz`, `GET /readyz` |
| `pass-signer` | Apple `.pkpass` + Google Wallet JWT signing | `POST /pass/apple`, `POST /pass/google` (`Content-Type: application/vnd.apple.pkpass`) |
| `photo-cdn` | Stores and serves the photos and logos, over S3 | upload + `GET https://cdn.dynolabs.io/p/<slug>` |
| `linkedin-oauth` | Server-side OAuth code-exchange + /v2/userinfo fetch | `GET /oauth/linkedin/authorize`, `GET /oauth/linkedin/callback`, `GET /oauth/linkedin/result` |
| `web-profile` | SSR public profile pages | `GET https://dynolabs.io/c/<slug>` |
| (shared) | Shared Go code | `api/shared/` |

Backend operator tooling (not a service — invoked by humans, lives under `api/`):

| Path | Role |
|---|---|
| `api/Makefile` | Local-loop convenience targets — `make build / test / vet / tidy / test-enrich / smoke-proxy / help`. CI still owns shipped artifacts; this is for the edit-test-smoke loop. |
| `api/services/vcard-api/cmd/smoke-proxy/main.go` | Operator probe that GETs `https://api.ipify.org` through the iogrid client and fails LOUDLY if the proxied IP equals the local egress IP. Invoked as `make smoke-proxy`. Source-of-truth for [`RUNBOOKS.md`](RUNBOOKS.md) "Verify the iogrid proxy is actually in the egress path". |
| `api/deploy/iogrid-proxy-creds.example.yaml` | Skeleton K8s `Secret` for `iogrid-proxy-creds` — empty values, instructional comments. Real values land out-of-band per [`SECURITY.md`](SECURITY.md). |

Data plane: **CNPG Postgres** `vcard-postgres-rw` (DATABASE_URL via `vcard-postgres-app` secret); migrations are idempotent `IF NOT EXISTS` statements (`Migrate` in `api/services/vcard-api/cards`), run by each `vcard-api` replica when it starts. A Postgres advisory lock lets one replica migrate at a time; the others wait. **SeaweedFS** for photos and logos (Deployment `objectstore`, its S3 port only, bucket `vcard-photos`, env `S3_BUCKET` of `photo-cdn`). It took the place of MinIO on 2026-12-24.

**One-time clean-up.** `leads`, `scan_events` and `wallet_registrations` have a foreign key to the card (`ON DELETE CASCADE`). The first start of the version that adds these keys deletes the rows whose card no longer exists. This cannot be undone: back up the database before that rollout.

**Two versions of a card.** If a card on the phone has the link of a card in the account but is another record with other details, signing in (either way) leads to `app/merge.tsx`. Until the user has chosen, both versions stay on the phone, no picture of either is uploaded, and the Account tab shows that the choice is open. Each card is its own `POST /v1/cards/claim`: that call answers 200 also when it could not do what was chosen, so the app looks for the card in `resolved` before it removes this phone's version.

**Cards made before the sign-in.** The same call, without a choice, attaches them to the account at the sign-in. If it gets lost, the app repeats it when the Cards tab opens and before it asks for the deletion of the account, as long as a card on the phone has a link and no owner. The phone's version of a card of the account is left out: it waits for the choice of the user.

**Pictures that have to go.** `photo_deletions` is a transactional outbox: the statement that deletes a card also queues the removal of its images, and so does an edit that takes the photo or logo off a card or points it at a picture elsewhere. `PhotoCleaner` in `vcard-api` works the queue off and is done with a row only when `photo-cdn` has confirmed (at least once; removing twice is harmless). A failed try is repeated after 30 to 60 seconds, then after twice as long each time, up to an hour. Any number of replicas may run it: a row is claimed with `SKIP LOCKED` by moving its next try into the future. How the request is signed: [`SECURITY.md`](SECURITY.md).

A new picture has the same name in the store as the one before it, so a late removal must not take it. Two rules see to that. The card decides: when the time has come (a minute after the edit), a picture that the card shows stays. And `photo-cdn` announces an upload to `vcard-api` (`POST /v1/c/{name}/access`) before it stores anything: that moves the row an hour away. An upload that was never saved to its card therefore goes after an hour. While a removal of that picture is being carried out, an upload or a Save that changes it waits for one second at most and is then answered with 503: the app keeps the picture or the edit and sends it again later. The row of a removed picture stays, with the time `infinity`, until the next upload: a second phone that still sends the old address gets a card without a picture, not one with a dead link.

A phone's copy of a card may be older than the server's. So the app sends a picture with an edit only if its user changed that picture on this phone, and remembers it on the card (`unsent`) when the server did not answer. An edit without an answer also survives a sign-in: only the pictures that were not changed here are then taken from the server. App builds of May 2026 send the whole card; the server knows them by the missing `X-Device-Id` and leaves the pictures as they are. Logos at `logo.clearbit.com`, which no longer exists, are cleared by `Migrate`.

Notes and tags of a scanned contact can be changed on several phones, also without a connection. `PATCH /v1/scans/{id}` replaces notes, tags, place name and event together, so the app keeps what the server had when it was last heard (`known`) and an edit that was sent without an answer (`tried`: it may have arrived), and sends an edit in three steps: get the server's copy, take over each field that was changed only there (tags: all changes of both sides), send the result with `If-Match: "<updatedAt>"`. If another phone was faster the server answers 412 and the app starts again. Notes that were changed on both phones cannot be combined: the text that arrives last stays, unless the other one holds it. Without `If-Match` (older apps) the last one wins, as before. A scan stored by the app of May 2026 has no `known`: `guess` in `lib/scans.ts` decides by its times what was changed there, and in doubt keeps both sides' tags and any notes over none.

**What others write.** `vcard-api` looks for slurs, sexual insults and threats in the words of other people at the moment it hands them out, and marks an entry that has one with `"offensive": true`: in `GET /v1/leads`, `/v1/scans/connections`, `/v1/blocks` and `/v1/c/{slug}` (package `api/services/vcard-api/offensive`, the list in `words.go`). Nothing is refused or left out, and the database holds no mark: a better list counts for old entries too. The app covers such an entry until its user taps "Show", and Block, Report and Delete work without that. A phone keeps the mark with its copy of a scanned card, for the list and for a time without a connection. The page of the contact renews that copy each time the server answers; a contact that an older version stored, or that came from a code holding the contact itself, has no mark before that.

## Deploy

CI publishes images to `ghcr.io/dynolabs-io/vcard/api/<svc>:<short-sha>` (no `:latest`) via `.github/workflows/api-build.yml` (paths-filtered to `api/**`). Flux reconciles from the private deployment repository, one manifest per service. Image bumps in those manifests (tag and digest) are **manual today** — see [`RUNBOOKS.md`](RUNBOOKS.md) `### Bump backend image SHA` and the auto-bump workflow gap in [`STATUS.md`](STATUS.md).

iOS builds: `.github/workflows/ios.yml` has two jobs. `simulator` runs the Maestro gate on every push to `main` that touches the app. `release` is started by hand after the server is live: it signs with the team's shared certificate, uploads to TestFlight and assigns the Founders group. See [`RUNBOOKS.md`](RUNBOOKS.md) "Release order".

## External integrations

| Integration | Purpose | Wire format / notes |
|---|---|---|
| Apple Sign In | Mobile auth (primary) | iOS-native SIWA → server-side JWS verification against Apple's JWKS, then HS256 session token |
| LinkedIn OAuth (OIDC) | Mobile auth (secondary) | Server-side code-exchange via `linkedin-oauth`; `openid profile email` scope returns `sub/email/name/picture/given_name/family_name` only — see [`adr/0003-linkedin-vanity-via-url-prompt.md`](adr/0003-linkedin-vanity-via-url-prompt.md) |
| iogrid residential proxy | LinkedIn vanity enrichment for `POST /v1/enrich/linkedin` | SOCKS5 inside TLS to `proxy.iogrid.org:443` — `tls.Dial` first (Traefik `HostSNI`), THEN RFC 1928/1929. See `api/services/vcard-api/enrich/linkedin.go` + [`PRINCIPLES.md`](PRINCIPLES.md) §iogrid |
| Apple Wallet (pass-signer) | `.pkpass` strip pack | Composes **all** assets (photo + brand logo + brand color) on full 1125×432 canvas — no Photo-OR-Logo picker. See [`PRINCIPLES.md`](PRINCIPLES.md) §wallet-strip |
| Google Wallet (pass-signer) | JWT-signed pass link | Issuer + service-account JSON not yet provisioned (see [`STATUS.md`](STATUS.md) operator-actions) |
