# Security

> 📐 PERMANENT canon. Threat model, identity model, and secrets policy for dynolabs-io/vcard. Generic OpenOva platform security (zero-trust, SPIFFE/SPIRE, vault → ESO → ephemeral) lives in user-global; this doc is repo-specific.

## Identity

| Provider | What we trust | How we verify |
|---|---|---|
| **Apple Sign-In** (primary on iOS) | The `identityToken` JWS shipped by the SIWA system framework | `api/services/vcard-api/auth/apple.go` — server fetches Apple's JWKS, verifies the JWS (RS256, as Apple signs), checks `aud == APPLE_BUNDLE_ID` and the `sub` claim. Email may be a relay address (per Apple); accepted. |
| **LinkedIn OAuth** (secondary) | An assertion signed by `linkedin-oauth` after the server-side code exchange | `linkedin-oauth` returns `{profile, assertion}` to the app; the app posts only the assertion to `vcard-api /v1/auth/linkedin`, which checks its HMAC and 5-minute expiry (`api/shared/assertion`). Identity fields sent by the app are ignored. The key is derived from `VCARD_HMAC_SECRET`, so both services must mount the `vcard-hmac` secret. |

After either path succeeds, `vcard-api` issues its own HS256 JWT (type `SessionClaims` in `api/services/vcard-api/auth`) signed with `VCARD_HMAC_SECRET` (32-byte hex secret, K8s secret `vcard-hmac`). All `/v1/*` endpoints that require auth (`/users/me`, `/cards*`, `/scans*`, `/leads*`, `/inbox/reach`, `/blocks*`, `/reports`, `/cards/claim`, `/enrich/linkedin`) use the same `Authorization: Bearer …` header.

A session whose account no longer exists gets 401 on every route that needs a session, and on `POST /v1/cards`. The app then signs itself out, and the cards and scans on the phone stay: an expired session gets the same 401 as a deleted account, so a 401 alone is no order to erase anything. If another account signs in on that phone later, it receives the scans, without a "Reveal me" that the account before it had switched on. After a plain sign-out it receives only the scans that had not been sent yet, also without.

There is one exception. The app stores that it has sent `DELETE /v1/users/me` before it sends it. If the answer never arrives, also across a restart, the next 401 means that the deletion worked: the app then removes the account's cards and all scans from the phone and tells the user. Not if the session itself is over (its `exp` has passed, or passes within a day: the phone's clock may be wrong): then the app only signs out, and nothing is erased. If the account answers instead, the mark is removed, unless the user has asked for the deletion once more since the app put that question.

While that request is on its way, any other request that is refused waits for its answer, up to 20 seconds, before the app decides what the refusal means: a card that was made in the account and never sent must not be published after it, as a card of the phone. For the same reason such a card stays on the phone, and is not sent by itself, if the user signs out by hand after an answer got lost, or if the session is over by then.

**Device identity.** An app that is not signed in proves which cards are its own with its device id, in the header `X-Device-Id` and nowhere else: never in an address, because addresses end up in access logs. The id is a random UUID from the operating system, made at the first start. An id from an older build stays as it is: with a new one its owner would lose the cards. The server never returns it to other callers.

When `VCARD_HMAC_SECRET` is unset the pod boots with an ephemeral 32-byte random secret + a `slog.Warn` that sessions will invalidate on restart. Production must set it.

## Secrets — what's in the cluster

All under ns `dynolabs` on the production cluster. Source-of-truth for refs is each `Deployment` manifest in the private deployment repository.

| Secret | Consumed by | Purpose | Provisioned? |
|---|---|---|---|
| `vcard-hmac` | `vcard-api` and `linkedin-oauth`, env `VCARD_HMAC_SECRET` | HS256 session tokens. Two more keys are derived from it, one per purpose: for the LinkedIn assertion between the two services, and for the request of `vcard-api` to remove pictures that no card shows any more | Yes, for both (`linkedin-oauth` since 2026-12-24) |
| `vcard-postgres-app` (CNPG-issued) | `vcard-api` env `DATABASE_URL` | PG connection string | Yes (CNPG-managed) |
| `iogrid-proxy-creds` | `vcard-api` env `IOGRID_API_KEY` / `IOGRID_WORKSPACE` / `IOGRID_PROXY_URL` | iogrid customer auth for LinkedIn-vanity enrichment | Yes (minted 2026-05-21). Canonical empty-shape lives in-tree at `api/deploy/iogrid-proxy-creds.example.yaml` (PR #3, 2026-05-22) — committed with empty values so the shape is discoverable without leaking real keys |
| `vcard-objectstore` | `photo-cdn` env `S3_*`, and the Deployment `objectstore` | The login of the photo store (SeaweedFS). A NetworkPolicy lets only Pods of the namespace `dynolabs` reach the store | Yes (2026-12-24, sealed in the deployment repository) |
| the wallet web-service secret | `vcard-api` and `pass-signer`, env `WALLET_WEBSERVICE_TOKEN` (the same value in both) | The key for the token of each Wallet pass is derived from it. The value itself is never in a pass | Not checked. While it is unset, the wallet web-service is closed |
| `ghcr-pull` | every `Deployment` `imagePullSecrets` | Pull `ghcr.io/dynolabs-io/vcard/api/*` images | Yes |
| `dynolabs-apple-pass` | `pass-signer` | Apple Pass Type ID `.p12` + key + WWDR cert | Yes (see [`STATUS.md`](STATUS.md)) |
| LinkedIn OAuth app | `linkedin-oauth` env `LINKEDIN_CLIENT_ID` / `LINKEDIN_CLIENT_SECRET` | Production OAuth app credentials | Yes (see [`STATUS.md`](STATUS.md)) |
| **`google-wallet-issuer`** | `pass-signer` | Google Wallet issuer ID + service-account JSON | **NO — operator action** |

The signing secret, the database, the store, the wallet and the LinkedIn values can also come from mounted files, without a Kubernetes Secret and without a variable that holds one: [`api/README.md`](../api/README.md) "Settings from files" lists the file names and says when a changed file counts. The production cluster uses the variables above.

Without its secret a surface runs in **stub mode**: today that is Google Wallet, where `pass-signer` answers 503.

The iOS release has its own secrets, in this GitHub repository: the App Store Connect API key, and the team's **shared** Apple Distribution certificate (`IOS_DIST_CERT_P12`, `IOS_DIST_P12_PASSWORD`). Every app of the team signs with that certificate. No workflow creates or revokes one; `scripts/test_ios_signing.py` holds that rule. None of them goes to ioGrid: `ios-archive-iogrid.yml` sees only `IOGRID_API_KEY`, in GitHub the key for ioGrid's builds. The proxy key of the same name in the cluster is another one.

## Secret operational rules

- **Never commit secret material.** `.gitignore` blocks `*.p12` / `*.p8` / `.env*` (verify before any `git add -A`).
- **Never log secret values or contact data.** The app's error reports (`/v1/crash`) carry steps, ids and counts, never the content of a card; the name of a file in an error text is replaced, with or without its ending, because a shared card is a file with the name of the person. Logs use redacted forms: `email_domain` (not full email), `redactVanity()` (first-3 + `***`), `hasVanity` (boolean, not the value). The `linkedin-oauth` `rawKeys` log line is the only place that surfaces field-presence — never the field values themselves.
- **Rotation: iogrid API key**. To rotate, mint a new one and `UPDATE api_key SET revoked_at=now() WHERE id='<old-id>'` in the iogrid `billing` DB. See [`RUNBOOKS.md`](RUNBOOKS.md) "Mint a fresh iogrid API key".
- **Rotation: session HMAC**. Rotating `VCARD_HMAC_SECRET` invalidates every active session. Coordinate with a release window.

## Photo CDN — uploads and serving

`photo-cdn` (`api/services/photo-cdn/main.go`) creates the `vcard-photos` bucket at its start if it is missing; with `STORE_BINDING_DIR` the bucket has to exist. Uploads go through the service (`PutObject`); reads stream from the service too (`GetObject`). There's no client-side presigned upload URL today — every byte transits via `photo-cdn`. This is intentional for Phase 0 (one round-trip simpler; bucket is invisible to the public). If/when we expose presigned uploads in the future, file an ADR.

When the owner takes a photo or logo off a card, or points the card at a picture elsewhere, its file goes about a minute after Save. `vcard-api` signs these removals like those for a deleted card, and `photo-cdn` removes a single picture on that signature only. A browser or phone that has loaded the picture may keep it for a day (`max-age=86400`).

## Threat surface — quick map

| Surface | Threat | Mitigation |
|---|---|---|
| `POST /v1/auth/linkedin` | Forged identity | Signed assertion required (see Identity). |
| `GET /oauth/linkedin/result` | Someone starts a sign-in, sends the link to a victim, and collects the result | The result needs a one-time `code` that travels only in the redirect to the app; redirects are limited to `dynolabs-vcard://oauth/linkedin`. |
| `PATCH` / `DELETE /v1/cards/{id}`, `POST /v1/cards/claim` | Changing someone else's card | A claimed card belongs to its user (`Bearer` session). An unclaimed card belongs to the device that made it (`X-Device-Id`). For edit and delete the rule sits in the SQL statement itself (`cards/access.go`); a claim attaches only cards of the calling device that have no user yet. Anyone else gets 403: the app then keeps the card and says so. |
| `DELETE /v1/leads/{id}`, `POST /v1/reports` | Deleting or reading an entry of someone else's Inbox | The owner check sits in the SQL statement itself. Another owner's entry gets the same 404 as an unknown one. |
| `GET /v1/cards` | Listing someone else's cards | The session's own cards, plus the unclaimed cards of the device in `X-Device-Id`. There is no query parameter for the device. |
| `POST /v1/enrich/linkedin` | Vanity-scrape abuse | Auth required (`Bearer` session token); rate-limit not yet wired (Phase 1). |
| Anyone with a profile slug | Lead leakage via `GET /c/<slug>` | Lead-form submissions land in `leads` table scoped to the card owner; `scan_events` (page views) is anonymous low-cardinality (city/country/ua_family only). |
| Photo upload / delete | Replacing someone else's photo; malicious payloads | `photo-cdn` asks `vcard-api /v1/c/{slug}/access` whether the caller owns the card, and refuses if it cannot ask. When a card is deleted there is no owner left to ask about: `vcard-api` then signs the removal itself, with a key derived from `vcard-hmac`, for one card and one minute. `photo-cdn` holds no key; it hands the signature to the same access check, which accepts it only while that removal is still open. Size cap + content sniff; bucket is private. |
| Card image URLs | Owner points `photoUrl` at an in-cluster address or at a server that never answers, or a file path of the phone ends up in a public card | An image address in a card must be https, else 400; the app never sends a `file:` address. `pass-signer` fetches images over https from known servers only (`fetch.go`), redirects included: our own CDN (`PHOTO_CDN_HOST`), and `media.licdn.com`, whose photo addresses the app writes into cards. `PICTURE_HOSTS` replaces the latter (names with commas between them; a leading dot stands for all names below it). All but our own CDN must have public addresses. With `PHOTO_CDN_URL` it asks `photo-cdn` for the pictures on `PHOTO_CDN_HOST` at that address, and takes nothing but the picture's name from the card. An image from anywhere else is left out of the pass or contact file. |
| `GET /pass/apple`, `GET /v/{slug}` | One person keeps `pass-signer` busy, and nobody else gets a pass | A finished pass or contact file is used again for up to ten minutes while the card is unchanged (`kept.go`); the card is read for every request, so a changed card is made again and a deleted one is not found from that moment on. Eight new ones are made at a time, at most two for one card and kind (online pass, offline pass, contact file). Those that wait take turns, also by card and kind: first the ones that had none in the last ten minutes, then the one whose turn is the longest ago (`places.go`), and pictures are drawn in the same order. After 5 seconds in the queue a caller gets 503 with `Retry-After`. All images of a card have 3 seconds together, and an image that is costly to decode is refused (`decodeImage`). An answer that nobody reads ends after a minute, or earlier when the unread ones take more than 16 MB (`answers.go`). There is no limit per caller: somebody with a few dozen cards can still make others wait or get a 503 for about a minute, and with hundreds of cards for longer. |
| New cards, leads, scan events and photos without a session | A stranger fills the database and the store | `ANON_WRITES_PER_MINUTE`: a total per route and process, 429 above it. It protects the storage, not the service: who uses the total up keeps other strangers out for that minute, never someone who is signed in. Off by default. |
| Other Pods of the same cluster | A break-in into a sibling product reaches our database, event port and internal routes | NetworkPolicies of the namespace: only the own Pods, the ingress controller (to the parts an Ingress names) and the database operator may connect. Measured from a foreign Pod on 2026-12-24: seven ports, all closed. A new Pod is refused for its first second, so a program must try again. What our Pods may call is not limited. |
| `POST /v1/internal/scan-events` | Inflated reach numbers | Refused when the request came through the ingress. |
| Wallet web-service | Forged registrations | Each pass has its own token: an HMAC over its serial number, with a key derived from `WALLET_WEBSERVICE_TOKEN`. Anyone can download a pass and read its token, so that token opens only this one pass. Closed while the variable is unset. Issuing a pass (`GET /pass/apple`) is public by design: it holds the same data as the public profile. |

## Audit + GDPR posture

- `users` table holds `name` + `email` + `linkedin_sub` / `apple_sub` + `linkedin_vanity`. `DELETE /v1/users/me` (Account tab → Delete account) erases the user, their cards, and the leads and reach numbers for those cards in one transaction, and answers as soon as the database has committed. The images are removed afterwards by the server itself, with retries, so a storage outage delays that step and does not cancel it; `DELETE /v1/cards/{id}` works the same way. The app also removes the account's cards and every scanned contact from the phone. What the user saved to iPhone Contacts stays, and a Wallet pass that somebody has already saved keeps the details on it. Not yet done: revoking the Sign in with Apple token at Apple, which needs a Sign in with Apple key.
- Besides `reports` (below), `leads` is the only place we hold a contact form's `from_name` / `from_email` / `from_phone` for someone NOT signed into Dynolabs — visible only to the target card's owner, who can delete one in the Inbox; retention policy not yet codified.
- `reports` holds what a card owner reports from the Inbox: who reported it, when, and a copy of the entry (name, e-mail, phone and message of a lead; name, e-mail, place and event of a connection), so that it can be judged after the person has removed the original. A report goes when the operator closes it, with the account of the reporter, with the account of the reported person, and by itself 90 days after it was made (`vcard-api` looks every hour). Whoever sent a lead has no account here: their request for erasure is done by hand ([`RUNBOOKS.md`](RUNBOOKS.md) "Reports from the Inbox"). The log gets one line for each report, with its id and kind only.
- A block hides one account from the Connections of one owner, for all cards and also for later scans, and goes with either account. It does not cover the public form: whoever fills that in has no account, and anybody can type any address. The list of blocked people shows a name only while that person reveals themselves to this owner.
- The nightly database dumps are kept for 14 days ([`RUNBOOKS.md`](RUNBOOKS.md)): a deleted account stays in them until then.
- A scan goes to the server only for a signed-in user, and only if it is a Dynolabs card; any other contact stays on the phone. A scan that was deleted on the phone without a connection, or after signing out, is deleted on the server as soon as that account is online there again: until then a name the user had revealed stays with the owner of the card. If the server has a scan whose answer never reached the phone, the app finds it by its card and time in the list of that account.
- We do NOT log raw OIDC userinfo bodies; only key-presence + raw-key-list (the log line `linkedin userinfo decoded` in `linkedin-oauth/main.go`).
