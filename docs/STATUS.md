# Status

> 📐 PERMANENT-refreshable. Snapshot of what's built today vs design. Update on every CODE-COMPLETE PR. Last refresh: **2026-12-25**.

## Built and running

| Surface | Where it runs | State |
|---|---|---|
| Mobile app — cards CRUD + QR render + QR scan + offline storage | TestFlight, build of 2026-05-23 | Shipped. Everything since 2026-12-23 is in the code and not yet in a build: among it the app's own icon and start picture, always light, true permission texts, the page that joins the cards of two phones |
| Apple Sign-In | `vcard-api /v1/auth/apple` | **Never worked before the change of 2026-12-23**: the server accepted only ES256, Apple signs with RS256. The repaired server runs since 2026-12-24, not yet walked on a device |
| LinkedIn OAuth sign-in | `linkedin-oauth` + `vcard-api /v1/auth/linkedin` | Server-side code exchange; `vcard-api` accepts only an assertion signed by `linkedin-oauth`, never a `sub` from the app. Not yet walked since the change of 2026-12-23 |
| LinkedIn vanity enrichment | `vcard-api /v1/enrich/linkedin` via iogrid SOCKS5+TLS | Switched off at iogrid since 2026-12-26. The app no longer asks for it ([ADR 0005](adr/0005-no-linkedin-look-up-in-the-app.md)); the route stays for older builds |
| Apple `.pkpass` signing | `pass-signer /pass/apple` | Shipped, certificate provisioned (see operator actions) |
| Google Wallet JWT | `pass-signer /pass/google` | Code shipped; issuer unprovisioned (see operator actions) |
| Photo CDN | `photo-cdn` over the SeaweedFS bucket `vcard-photos` | Running again since 2026-12-24. It was down since 2026-10-22, because the image of the old store (MinIO) was withdrawn. All 14 photos of the old store were copied and compared |
| Public web profile | `web-profile` (SSR) at `dynolabs.io/c/<slug>` | Shipped |
| Inbox (scans + reveal + blocks) | `vcard-api /v1/scans*`, `/v1/leads*` | Shipped. `/v1/reports` and deleting a call-back request run on the server since 2026-12-25; Block, Delete and Report in the app are in the code, not yet in a build. The server marks offensive entries since 2026-12-25; the app that covers them until "Show" is in the code, not yet in a build |
| Wallet web-service for push-updates | `vcard-api /v1/wallet/*` | Shipped (relies on pass-signer .p12) |
| iOS CI | `.github/workflows/ios.yml` — `simulator` (Maestro gate, no Apple secret) on push to main; `release` (signing, TestFlight, Founders group) by hand | The same walk also runs on a Mac of ioGrid (`ios-simulator-iogrid.yml`, by hand), green on `0e8b545` (2026-12-24). `release` has not run since the split. The last build that reached TestFlight is of 2026-05-23. See [`RUNBOOKS.md`](RUNBOOKS.md) "Release order" |
| Operator smoke probe — `make smoke-proxy` proves iogrid proxy is in the egress path | `api/services/vcard-api/cmd/smoke-proxy/main.go` + `api/Makefile` | Shipped at `a38edd6` (PR #3, 2026-05-22). See [`RUNBOOKS.md`](RUNBOOKS.md) "Verify the iogrid proxy is actually in the egress path" |
| iogrid Secret skeleton (shape contract, empty values) | `api/deploy/iogrid-proxy-creds.example.yaml` | Shipped at `a38edd6` (PR #3) |

## Open blockers — before a public launch

As of 2026-12-25. Closed the day before: Apple answers the team's API calls again (it refused them on 2026-12-23 because of an open agreement), the photo store is replaced, the database has a nightly dump, only the ingress and the own Pods reach the services. Since 2026-12-25 `vcard-api` runs `b829e10`, `pass-signer` `236fca3`, the other three `a5bcc37`, each of them the newest code of that service. `scripts/live_checks.py` passed all 31 checks from outside after that rollout.

| # | What | Who |
|---|---|---|
| 3 | The secrets `IOS_DIST_CERT_P12` and `IOS_DIST_P12_PASSWORD` of this repository hold an old, revoked certificate. Put the team's live one there, with its private key: [`RUNBOOKS.md`](RUNBOOKS.md) "The signing certificate". No app of the team can be released before. | Whoever holds its private key |
| 4 | Start the iOS release by hand, after row 3. No TestFlight build since 2026-05-23. | Release: [`RUNBOOKS.md`](RUNBOOKS.md) "Release order" |
| 5 | The privacy policy and the support page are written (`dynolabs.io/vcard/privacy/`, `/vcard/support/`) and wait for the mail address people can write to. The links on the Account tab open these two addresses since 2026-12-23, in the code and not yet in a build. Publish both pages before the app release: until then the links lead to a missing page, and App Store review needs both. | Platform (mailbox) |
| 6 | Revoking the Sign in with Apple token at account deletion needs a Sign in with Apple key. | Founder (Apple portal) |
| 7 | The nightly dumps lie on the same machine as the database, and the photos have no copy. A place outside that machine is not decided yet. | Platform |

## Open blockers — operator actions

Live state per 2026-05-23 in-cluster smoke (autonomous walk session):

| # | Credential | State | Evidence |
|---|---|---|---|
| ~~1~~ | ~~Apple Pass Type ID `.p12`~~ | ✅ **Already provisioned** | `pass-signer` Deployment mounts Secret `dynolabs-apple-pass` as volume `apple-pass-creds`. Pod log: `pass-signer loaded subject="Pass Type ID: pass.io.dynolabs.vcard" wwdr="Apple Worldwide Developer Relations Certification Authority"`, `stub=false`. Live `/pass/apple?slug=uk4kcdpm` returns HTTP 200 + 98 KB signed `.pkpass` with all 10 components + valid PKCS7 `signature` file. |
| ~~2~~ | ~~LinkedIn OAuth app client id + secret~~ | ✅ **Already provisioned** | `linkedin-oauth` Deployment pod log: `linkedin-oauth listening ... stub=false callback="https://api.dynolabs.io/oauth/linkedin/callback"`. Credentials injected via secretKeyRef at runtime (not shown in jsonpath but the `stub=false` proves the loader resolved them). |
| 3 | **Google Wallet API issuer** + service-account JSON | ❌ **Still pending** | `POST pass-signer:/pass/google` returns HTTP 503 with body `{"error":"stub-mode: Google Wallet issuer not yet provisioned"}`. Where to mint: console.cloud.google.com/google/wallet. Mount as K8s Secret in ns `dynolabs`. |

The Apple Pass + LinkedIn rows were stale in this file before 2026-05-23 (the doc predated the actual provisioning). Operator-action follow-up: only Google Wallet remains.

## Open blockers — iogrid substrate

| # | Blocker | Where it lives | Symptom |
|---|---|---|---|
| ~~1~~ | ~~Traefik intercepts TLS on `proxy.iogrid.org:443` before SOCKS5 can negotiate~~ | iogrid gateway-side | ✅ Resolved 2026-05-24, see [`ledger/TRACKER.md`](ledger/TRACKER.md) |
| ~~2~~ | ~~`iogridd` daemon registered but no live dispatch stream to `workloads-svc`~~ | iogrid daemon | ✅ Resolved 2026-05-24 with daemon 0.1.3, see [`ledger/TRACKER.md`](ledger/TRACKER.md) |
| 3 | `proxy-gateway` `ValidateApiKey` Connect RPC not wired | iogrid (separate ticket on `iogrid/iogrid`) | Production uses `DEV_API_KEYS` env static fallback — vcard-prod key set on the running Deployment 2026-05-21 |
| 4 | `dynolabs-bump-sha.yml` workflow missing | The private deployment repository | Image SHA bumps are manual, see [`RUNBOOKS.md`](RUNBOOKS.md) |
| 5 | `iogrid-proxy-creds` Secret in ns `dynolabs`: unpopulated on 2026-05-23, not checked since | Operator action — mint workspace + API key in iogrid `billing-svc`, then `kubectl create secret generic ...` per `api/deploy/iogrid-proxy-creds.example.yaml`. The Deployment already wires the three env keys with `optional: true` so the pod boots before this lands | `enrich.LinkedInClient.Enabled() == false` → enrich endpoint 200s with empty fields |

## Open issues — board

| Issue | Title | Label |
|---|---|---|
| [#1](https://github.com/dynolabs-io/vcard/issues/1) | v1: Dynolabs vCard — end-to-end build & deploy | `status/in-progress`, `area/mobile` |
| [#2](https://github.com/dynolabs-io/vcard/issues/2) | chore(repo): consider folding dynolabs-io/api into this repo as ./api/ | — (delivered 2026-05-21, awaiting close) |
| [#4](https://github.com/dynolabs-io/vcard/issues/4) | TBD-V01: scaffold canonical docs/ tree | — |

## Recent commits (last 14d)

```
a38edd6 feat(api,infra): route outbound HTTP via iogrid SOCKS5 proxy (first-customer integration) (#3)
c28c023 docs(claude): builds run on GitHub Actions, not locally
9eaf9a2 feat(enrich): drop Apollo, route LinkedIn enrichment via iogrid only
81b8da7 feat(mobile): pass LinkedIn vanity through to vcard-api at sign-in
85d932b fix(api): remove stray build binary + gitignore service binaries
a92b3de feat(enrich): self-only LinkedIn-via-iogrid fallback in /v1/enrich/email
9716250 docs(claude): reflect api/ subtree-merge in CLAUDE.md files
e5a6fd5 chore(api): relocate CI to vcard/.github/workflows/api-build.yml
29b944d Add 'api/' from commit 'e80cfcfc9fdcbd248e03309bbcc3337941cb832f'
e80cfcf feat(enrich): LinkedIn vanity enrichment via iogrid SOCKS5+TLS proxy
```

ADRs for the three major decisions in the last 7 days: [`adr/0001-subtree-merge-api.md`](adr/0001-subtree-merge-api.md), [`adr/0002-drop-apollo-iogrid-only.md`](adr/0002-drop-apollo-iogrid-only.md), [`adr/0003-linkedin-vanity-via-url-prompt.md`](adr/0003-linkedin-vanity-via-url-prompt.md).
