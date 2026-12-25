# Runbooks

> 📐 PERMANENT canon. Operator how-tos. Per-incident playbooks (when we have them) live in `runbooks/`; this file is the steady-state operator surface.

## Mobile dev — local

```bash
npm install
npx expo start            # opens dev tools
# or run a specific platform:
npm run ios               # macOS only
npm run android
npm run web

# Sanity gates (the same ones CI runs at the start):
npm run typecheck
npm run lint
node --test scripts/test_app.cjs   # the app's own code against a made-up server
```

The app icon, the start picture and the Android and web icons in `assets/images` are made from our mark, `scripts/mark.svg`. Never edit them by hand: change `scripts/make_pictures.cjs` and run `CHROME=/path/to/chrome node scripts/make_pictures.cjs`.

Edit screens under `app/`. Routes are file-based via `expo-router`. Don't hardcode URLs in components — always pull from `lib/config.ts`.

## Backend dev — local

```bash
cd api
# The modules must be named: `go build ./...` does not work from the workspace root.
go build ./services/{vcard-api,pass-signer,photo-cdn,linkedin-oauth,web-profile}/... ./shared/...
go test ./services/vcard-api/...   # needs TEST_DATABASE_URL (a throwaway Postgres) for the ownership tests
# Single service:
cd services/vcard-api
go run .                  # listens on :8080
curl localhost:8080/healthz
```

The Go workspace pin is `api/go.work` (lists the 5 service modules, `shared` and `testing/walk`, which is in no image). `go.work.sum` is committed for reproducibility.

## Mobile build / release

**Builds run in GitHub Actions only — never run `eas build` locally.**

| Workflow | What it does |
|---|---|
| `.github/workflows/ios.yml`, job `simulator` | On push to `main` when the app, its assets, `package*.json`, `.maestro/**` or the workflow change. macOS runner → `npx expo prebuild` → CocoaPods → build for the simulator → Maestro flows. Needs no Apple secret, and talks to a closed local port instead of the live API |
| `.github/workflows/ios.yml`, job `release` | Only by hand, after `simulator` passed. Checks the signing certificate → renews the profile `Dynolabs vCard App Store` → archive → TestFlight upload → `Founders` group |
| `.github/workflows/ios-archive.yml` | In a pull request that changes the native project, or by hand. Runs `scripts/ios-build.sh`: a clean checkout becomes the unsigned `build/App.xcarchive`, without any secret. It is an artifact of the run for 7 days, to compare one of ioGrid with: start it by hand with the same `install-way`, before `main` moves on. The build number, the version of macOS and the path of the build folder differ in every pair, 16 bytes of `Assets.car` can |
| `.github/workflows/ios-archive-iogrid.yml` | Only by hand, on `main`. A trial: runs `scripts/ios-build.sh` on a Mac of ioGrid, for the days when GitHub has none free. The choice `install-way` says who signs it, see "An app for testers without the team's certificate" below. No secret of Apple's goes there; the archive is an artifact of the run for 3 days. Do not sign it before it was compared with one from a Mac of GitHub. Needs the repository secret `IOGRID_API_KEY`, ioGrid's key for builds: not the proxy key of the same name below |
| `.github/workflows/ios-simulator-iogrid.yml` | Only by hand, on `main`. The same walk through the app as the job `simulator`, by `scripts/ios-simulator.sh` on a Mac of ioGrid, for the days when GitHub has none free. Then a second walk through the signed-in app (`.maestro/20-signed-in.yaml`), with our real `vcard-api`, `pass-signer` and `linkedin-oauth` beside the simulator and a stand-in for LinkedIn (`api/testing/walk`). The pictures are those of an iPhone 16 Pro; whoever runs the script by hand gets the larger ones for the App Store with `IPHONE=iPhone-17-Pro-Max`. The flows, their pictures and the app's log are an artifact of the run for 7 days. `release` does not look at it: that job needs its own `simulator` |
| `.github/workflows/asc-assign-build.yml` | `workflow_dispatch` only — re-assigns a specific build to `Founders` if the post-upload assign step failed |

### Release order

The server goes first, the app is released on purpose:

1. Merge to `main`. `api-build.yml` publishes the five images.
2. Roll the services whose code has changed: `vcard-api` first, wait until it is ready, then the others ("Bump backend image SHA" below). `scripts/live_checks.py` must pass.
3. Actions → **iOS TestFlight** → *Run workflow* on `main`.

The new app cannot list its cards on the old server, which wants the device id in the address. App builds of May 2026 lose these things on the new server, until the new build is installed:

| Older build | What happens |
|---|---|
| Sign in with LinkedIn, import from LinkedIn | Refused |
| Upload a photo or logo | Refused, signed in or not |
| Edit a card that no account owns | The change stays on the phone, others see the old card |
| Edit a card whose photo or logo was changed on another phone since | Nothing is lost: the texts are saved, the pictures stay as the server has them. These builds send the whole card with their old pictures, so the server takes no picture from them (it knows them by the missing `X-Device-Id`) |
| Delete a card that no account owns | It only looks done: the card stays public |

### An app for testers without the team's certificate

`INSTALL_WAY=own-account bash scripts/ios-build.sh` builds the app for testers who sign it with a free Apple account of their own. Apple gives such an account no Sign in with Apple, so permission and button are left out (`app.config.js`); the script fails if only one of the two is gone. Without the switch, or with `team`, the app is the usual one. `ios.yml` does not know the switch.

- Who signs has to add the application identifier of the tester's own profile to `build/App.entitlements`: the app keeps its session in the keychain.
- Each archive has a higher build number than the one before (the time in UTC, as in `release`), so an iPhone that has the app takes the next one for newer.
- Tell testers: whoever signed in with Apple before does not find that account in this app. LinkedIn makes another one, without the old cards.

### The signing certificate

`release` signs with the team's **shared** Apple Distribution certificate. It never creates and never revokes one: Apple expires a TestFlight build the moment its certificate is revoked, in every app of the team. The scheme and `scripts/ios_signing.py` are those of `iogrid/iogrid`.

| Secret of this repository | Content |
|---|---|
| `IOS_DIST_CERT_P12` | base64 of a `.p12` file with one *Apple Distribution* certificate of the team **and its private key** |
| `IOS_DIST_P12_PASSWORD` | the password chosen when exporting that file; not empty |

To set them, on the Mac whose keychain holds the key: Keychain Access → login → *My Certificates* → *Apple Distribution: …* → Export as `.p12`. The entry must unfold to show a private key. Then:

```bash
base64 -i dist.p12 | gh secret set IOS_DIST_CERT_P12 --repo dynolabs-io/vcard
gh secret set IOS_DIST_P12_PASSWORD --repo dynolabs-io/vcard   # asks for it
rm dist.p12
```

`release` checks this before any build work. When it stops:

| The error says | What a person has to do |
|---|---|
| Apple wants an agreement accepted first | No secret is at fault. The team's Account Holder accepts it at developer.apple.com/account or in App Store Connect under Business. Then run the workflow again |
| The certificate is not among the live ones, or has expired | Export the live shared certificate as above and set both secrets. **Do not revoke a live certificate to make room** |
| App Store Connect refused the API key | Renew the three `APP_STORE_CONNECT_*` secrets |

## Backend build / release

CI fires on push to `main` when `api/**` changes:

| Workflow | What it does |
|---|---|
| `.github/workflows/api-build.yml` | Matrix builds all 5 services in parallel → `docker buildx` → push `ghcr.io/dynolabs-io/vcard/api/<svc>:<short-sha>`, no `:latest`. The step *Name of the image* of each job prints it with its digest |

### LinkedIn sign-in needs `vcard-hmac` in `linkedin-oauth`

`linkedin-oauth` signs what `vcard-api` verifies, so its Deployment needs the same secret. Without it, LinkedIn sign-in is refused (import still works):

```yaml
- name: VCARD_HMAC_SECRET
  valueFrom:
    secretKeyRef: { name: vcard-hmac, key: secret }
```

A rollout starts with `vcard-api`: `photo-cdn` depends on one of its routes. A service whose code has not changed keeps its image. What older app builds lose is listed under "Release order" above.

### Bump backend image SHA in production (manual today)

The auto-bump workflow is not wired yet (see [`STATUS.md`](STATUS.md)). The back end has its own Flux unit, `vcard`, since 2026-12-24: what is merged to `main` of the private deployment repository, in the folder of the `dynolabs` app, is applied within minutes. To roll a backend change, on a branch of that repository:

```bash
# vcard-api first, the others once it is ready. Only a service whose code has changed
# moves; in a checkout of this repository, for each service, no output = no change:
git diff --stat <tag that runs> <new tag> -- api/shared api/services/<service>

# IMAGE is what the step "Name of the image" printed: name, tag and digest.
# The tag is for reading, the digest decides: a tag can be written again.
IMAGE=ghcr.io/dynolabs-io/vcard/api/vcard-api:<short-sha>@sha256:<digest>
SERVICE=${IMAGE%%:*}; SERVICE=${SERVICE##*/}
sed -i -E "s|image: ghcr.io/dynolabs-io/vcard/api/${SERVICE}:.*|image: ${IMAGE}|" ${SERVICE}.yaml
```

Commit the file, open a pull request and merge it. Then:

```bash
kubectl -n flux-system get kustomization vcard        # Ready, at the merged revision
# vcard-api is ready when this says "successfully rolled out", which also means that
# no old one runs any more. Only then the others.
kubectl -n dynolabs rollout status deploy/vcard-api --timeout=300s
```

**The order matters.** `photo-cdn` announces every upload to `vcard-api`. An older `vcard-api` does not have that route: every upload is refused (405).

Wait for each of the others with the same `rollout status`: until then an old one may answer. Then run `python3 -I scripts/live_checks.py` from this repository. It makes one test card on the live system, tries what a stranger must not be able to do, and deletes the card again.

**Before a rollout that changes the database**, make a dump: "Database: dump and restore" below.

**To go back:** suspend the unit first, or Flux puts the new version back within ten minutes. Then undo **only the services that this release changed**, in the order below: `rollout undo` puts a service on the version before its own last change, also when that was an older release. Never delete the unit while it is active: it removes what it applied.

```bash
kubectl -n flux-system patch kustomization vcard --type merge -p '{"spec":{"suspend":true}}'
kubectl -n dynolabs rollout undo deploy/<service>
```

**Going back past a change of `photo-cdn`: never `vcard-api` alone.** When the release changed both, take `photo-cdn` back first and wait until it is ready, then `vcard-api`. Two things go wrong otherwise:

- The newer `photo-cdn` is refused every upload, as above.
- Each upload leaves a row in `photo_deletions` that comes due an hour later. The newer `vcard-api` then looks at the card and keeps a picture that is shown. An older one does not look: together with the newer `photo-cdn` it removes the picture, for good. The older `photo-cdn` refuses such a request (400), so with that one in place nothing is lost.

A `vcard-api` from before the table `reports` does not remove reports after 90 days. The newer one makes up for it when it runs again.

## Database: dump and restore

The CronJob `vcard-pg-dump` writes a dump every night at 02:30 in Muscat to the volume claim `vcard-pg-dump`, reads it back whole, and removes dumps older than 14 days. The dumps lie on the same machine as the database: they help against a wrong deletion or a bad update, **not when the machine is lost**. Photos are not in them.

```bash
# One more dump now:
kubectl -n dynolabs create job vcard-pg-dump-now --from=cronjob/vcard-pg-dump
kubectl -n dynolabs wait job/vcard-pg-dump-now --for=condition=complete --timeout=120s
```

A file is named after the Pod that wrote it. A file of 0 bytes is a try that failed. The dumps hold personal data: do not copy them off the cluster.

To restore, start a Pod in the namespace with the image of the database (user 26), the claim `vcard-pg-dump` read-only and an empty volume `/work`. Restore into an empty database there first and look at the counts:

```bash
export PGHOST=/work PGDATA=/work/data PATH=$PATH:/usr/lib/postgresql/16/bin
initdb -A trust && pg_ctl -w -o "-k /work -c listen_addresses=''" start && createdb vcard
pg_restore --exit-on-error --no-owner --no-privileges -d vcard /dumps/<file>.dump
psql -d vcard -c 'select count(*) from cards'
```

Tried this way on 2026-12-24: all eight tables had the counts of the live database. To put it back into production, suspend the Flux unit `vcard` (above), scale `vcard-api` to 0, restore with `--clean --if-exists` into `vcard-postgres-rw` with the login of the Secret `vcard-postgres-app`, scale `vcard-api` up again and resume the unit. That last step has not been tried.

## Reports from the Inbox

A card owner can report a call-back request (`lead`) or a person who has revealed themselves (`connection`). Look every day: the app promises that we look into every report, and Apple wants a timely answer. The log of `vcard-api` has one line for each, `inbox entry reported`.

```bash
kubectl -n dynolabs exec -it vcard-postgres-1 -c postgres -- psql -d vcard
```

| To do | In `psql` |
|---|---|
| Read what is open, the oldest first | `SELECT id, created_at, kind, reporter_user_id, reported_user_id, jsonb_pretty(content) AS content FROM reports ORDER BY created_at;` |
| Close one, after it was judged. This deletes the copy too | `DELETE FROM reports WHERE id = '<id>';` |
| Erase what somebody sent through the public form, when they ask for it | `DELETE FROM reports WHERE kind = 'lead' AND lower(content->>'email') = lower('<address>'); DELETE FROM leads WHERE lower(from_email) = lower('<address>');` |

A report that nobody closes goes by itself after 90 days ([`SECURITY.md`](SECURITY.md) "Audit + GDPR posture").

To remove the account of somebody who abuses the app (`reported_user_id`), with its cards, their pictures and the reports about it, as "Delete account" in the app does. It cannot be undone, and nothing stops the person from signing in again with an empty account:

```sql
BEGIN;
SELECT id FROM users WHERE id = '<reported_user_id>' FOR UPDATE;
WITH gone AS (DELETE FROM cards WHERE user_id = '<reported_user_id>' RETURNING slug)
INSERT INTO photo_deletions (slug) SELECT slug FROM gone
ON CONFLICT (slug) DO UPDATE SET next_try_at = now();
DELETE FROM users WHERE id = '<reported_user_id>';
COMMIT;
```

## Mint a fresh iogrid API key for vcard-prod

If the existing key (last-four `0506`, id `efd20c9d-…`) is revoked or rotated, mint a new one, with access to the iogrid cluster:

```bash
kubectl exec -i -n iogrid iogrid-pg-1 -c postgres -- psql -U postgres -d billing -e <<'SQL'
WITH gen AS (
  SELECT 'iog_' || encode(gen_random_bytes(32), 'hex') AS plaintext
),
inserted AS (
  INSERT INTO api_key (
    id, workspace_id, label, key_hash, last_four, tier,
    allowed_categories, geo_target, kyc_verified
  )
  SELECT
    gen_random_uuid(),
    '11111111-2222-3333-4444-555555555555'::uuid,
    'vcard-prod-linkedin-enrich',
    encode(digest(plaintext, 'sha256'), 'hex'),
    right(plaintext, 4),
    'PAYG',
    'social-intel',
    'US',
    false
  FROM gen
  RETURNING id, workspace_id, label, last_four, tier, created_at
)
SELECT gen.plaintext AS plaintext_key, inserted.*
FROM gen, inserted;
SQL
```

Plaintext is one-time — capture it into the founder's password manager AND replace it in the `iogrid-proxy-creds` Secret in ns `dynolabs`:

```bash
kubectl -n dynolabs create secret generic iogrid-proxy-creds \
  --from-literal=IOGRID_API_KEY='iog_…' \
  --from-literal=IOGRID_WORKSPACE='vcard-prod' \
  --from-literal=IOGRID_PROXY_URL='proxy.iogrid.org:443' \
  --dry-run=client -o yaml | kubectl apply -f -
kubectl -n dynolabs rollout restart deploy/vcard-api
```

Also update the proxy-gateway's `DEV_API_KEYS` env on the running iogrid Deployment (until the ValidateApiKey RPC lands — see [`STATUS.md`](STATUS.md) blocker #2):

```bash
kubectl -n iogrid set env deploy/proxy-gateway \
  DEV_API_KEYS='iog_…=11111111-2222-3333-4444-555555555555'
```

The full wire-format gotchas (key prefix, hash, workspaces-table shape, outer-TLS-before-SOCKS5) are in [`PRINCIPLES.md`](PRINCIPLES.md) §iogrid.

The canonical Secret skeleton lives in-tree at `api/deploy/iogrid-proxy-creds.example.yaml` (PR #3) — empty values, instructional comments. Treat as the shape contract; never commit a real `iog_` key.

## Verify the iogrid proxy is actually in the egress path (`make smoke-proxy`)

> Source: previously `README.md` "Proxy mode (iogrid residential SOCKS5+TLS) → Smoke test" + `api/services/vcard-api/cmd/smoke-proxy/main.go` (PR #3, merged 2026-05-22 as `a38edd6`). Folded here on 2026-05-23.

The LinkedIn enrichment client always returns 200 with empty fields on transport failure (graceful-skip is the contract per [`PRINCIPLES.md`](PRINCIPLES.md)) — that hides a misconfigured proxy in production. The `make smoke-proxy` probe fails LOUDLY so operators catch `IOGRID_API_KEY` rotations, gateway outages, and Traefik mis-wiring before a real LinkedIn lookup silently degrades.

### What it does

`api/services/vcard-api/cmd/smoke-proxy/main.go` reuses the exact `enrich.LinkedInFromEnv()` client (same `Transport.DialContext` that vcard-api itself uses), GETs `https://api.ipify.org?format=json`, and asserts the returned IP is NOT the local egress IP. Non-zero exit on any failure; logs `smoke-proxy PASS` + the proxied IP + latency on success.

### How to run

```bash
cd api
IOGRID_WORKSPACE=vcard \
IOGRID_API_KEY=iog_… \
IOGRID_PROXY_URL=proxy.iogrid.org:443 \
  make smoke-proxy
```

Exit codes:

- `0` → proxy is in the path; egress IP ≠ local IP.
- `1` → transport failure (proxy unreachable, TLS handshake failed, SOCKS5 auth rejected, CONNECT rejected, etc.) OR `proxy egress IP == local egress IP` (proxy bypass — fail loudly).
- `2` → env not set (the Makefile target's preflight refuses to invoke without `IOGRID_API_KEY` + `IOGRID_WORKSPACE`).

### Other Makefile targets

`api/Makefile` (PR #3) ships these convenience targets for local loops. CI still owns shipped artifacts (`.github/workflows/api-build.yml`); this is only for the local edit-test-smoke loop:

```
make build         # go build ./... across the workspace
make test          # go test ./... across the workspace
make test-enrich   # go test -v ./services/vcard-api/enrich/... (offline)
make vet           # go vet ./...
make tidy          # go mod tidy per service module
make smoke-proxy   # the probe above
make help          # auto-generated from ## comments
```

## Install `iogridd` on the founder's Mac

Required for `POST /v1/enrich/linkedin` to actually fetch LinkedIn pages (iogrid needs a live provider):

```bash
# One-shot installer from the published Phase 0 release.
curl -fsSL https://raw.githubusercontent.com/iogrid/iogrid/main/installer/macos/install-iogridd.sh | bash

# After install:
launchctl list | grep iogridd
# Should show a running PID and exit code 0.
```

The installer handles daemon download, launchd registration, and `social-intel` category opt-in. After install, `workloads-svc` in the iogrid cluster should see one online provider and `proxy-gateway` dispatches will succeed.

## Smoke-test an enrichment end-to-end

With access to the cluster:

```bash
# 1. Get an auth token (any signed-in user works):
TOKEN=<paste from device or mint via /v1/auth/apple in dev>

# 2. Fire the enrichment:
kubectl -n dynolabs run -it --rm sm --image=curlimages/curl --restart=Never --command -- \
  curl -s -w '\nHTTP %{http_code}\n' \
    -X POST -H "Content-Type: application/json" -H "Authorization: Bearer ${TOKEN}" \
    -d '{"vanity":"satyanadella"}' \
    http://vcard-api.dynolabs.svc:80/v1/enrich/linkedin

# Expected:
# - With iogridd running:   {"title":"...","company":"Microsoft","companyDomain":"microsoft.com",...} HTTP 200
# - Without iogridd:        {"title":"","company":"",...}  HTTP 200 (graceful skip — see proxy-gateway logs)
```

## Watch proxy-gateway logs for dispatch outcomes

```bash
kubectl -n iogrid logs deploy/proxy-gateway --tail=20 --since=5m | jq -c 'select(.msg=="proxy_audit")'
# Look for event_kind ∈ {accepted, rejected} and reason for the failures.
```
