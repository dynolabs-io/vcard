# dynolabs-io/api

Go microservices backend for the Dynolabs vCard mobile app.

| Service | Path | Purpose |
|---|---|---|
| `vcard-api` | `services/vcard-api/` | Cards CRUD + slug resolution |
| `pass-signer` | `services/pass-signer/` | Apple `.pkpass` + Google Wallet JWT signing |
| `photo-cdn` | `services/photo-cdn/` | S3-backed avatar storage and serving |
| `linkedin-oauth` | `services/linkedin-oauth/` | LinkedIn OAuth callback + profile fetch |
| `web-profile` | `services/web-profile/` | SSR public profile page (`dynolabs.io/c/<slug>`) |

## Architecture
- Go 1.25, single workspace (`go.work`) covering all services
- Each service builds to a distroless static binary
- HTTP `:8080` per service, `/healthz` and `/readyz` on every service
- CAP-AP design: PostgreSQL source-of-truth, NATS for replication, eventual consistency
- Stub-mode flags let services deploy before external credentials (Apple Pass cert, LinkedIn OAuth, Google Wallet) are provisioned

## CI/CD
GitHub Actions (`.github/workflows/api-build.yml`):
1. Matrix-builds all 5 services on push to `main`
2. Pushes SHA-tagged images to `ghcr.io/dynolabs-io/vcard/api/<service>:<sha>`; there is no `:latest`

## Deployment
By Flux, from manifests that pin the image by tag and digest. Both are raised by hand.

## Settings from files
On a platform that mounts secrets as files, these variables replace the older ones that hold a secret. Without them every service goes by the older variables. An error names the file, never what it holds.

| Variable | Meaning |
|---|---|
| `VCARD_FILES_DIR` | Folder with one file per value, see below. One trailing line break is ignored |
| `DB_BINDING_DIR` | `vcard-api`: folder with `host`, `port`, `database`, `username`, `password`, `sslmode`, `ca.crt` (may be empty). Goes before `DATABASE_URL`. With either of them: while the database is not up, `/healthz` is 200, `/readyz` 503, and the service tries again after a growing pause |
| `STORE_BINDING_DIR` | `photo-cdn`: folder with `endpoint` (with scheme), `bucket`, `region`, `access-key-id`, `secret-access-key`, `path-style` (`true` or `false`), `ca.crt` (may be empty). Goes before `S3_*`. The bucket has to exist |
| `VCARD_STRICT` | `true`: no start without the folder of the database or of the store, and `signing-value` for `vcard-api` and `linkedin-oauth` |
| `WALLET_ENABLED` | `true`: Apple Wallet with the files below; while one is missing it is off and the log says so. `false`: off. Goes before `WALLET_WEBSERVICE_TOKEN` and `APPLE_PASS_*_PATH` |
| `LINKEDIN_ENABLED` | The same for LinkedIn sign-in and `LINKEDIN_CLIENT_ID`, `LINKEDIN_CLIENT_SECRET` |
| `ANON_WRITES_PER_MINUTE` | Total of new cards, leads, scan events and photos without a session, for each of the four and each process. Above it 429 with `Retry-After`. Requests that are refused for another reason count too, except photos for a card the caller does not own. Default 0: no limit |
| `PHOTO_CDN_URL` | Also in `pass-signer`: pictures on `PHOTO_CDN_HOST` (with its port, when the public address has one) are fetched from there |
| `PICTURE_HOSTS` | `pass-signer`: the other servers it takes pictures from, over https and at public addresses only. Default `media.licdn.com`; names with commas between them, a leading dot stands for all names below it |

A mounted file can change while a service runs:

| File | Used by | A new value counts |
|---|---|---|
| `signing-value` (32 bytes or more, taken as they are; the older `VCARD_HMAC_SECRET` is hex) | `vcard-api`, `linkedin-oauth` | after a restart of both; every session ends |
| the database folder | `vcard-api` | after a restart. A new `ca.crt` from the next connection on, if there was one at the start |
| the store folder | `photo-cdn` | after a restart |
| `wallet-updates` | `vcard-api`, `pass-signer` | with the next request. Passes issued before are no longer updated |
| `passcert.pem`, `passkey.pem`, `wwdr.pem` | `pass-signer` | with the next pass. Files that do not fit together leave the older ones in use |
| `linkedin-id`, `linkedin-value` | `linkedin-oauth` | with the next sign-in |

## Self-test
`vcard-api self-test --api <address> --photos <address> --web <address>` makes a card with a picture on a running system, reads both back and deletes them. That the store really lets go of the picture is not tested: `vcard-api` removes it later and tries again until it is gone. When strangers have used up `ANON_WRITES_PER_MINUTE`, the test waits for the next minute once. It prints one line, starting with `--pass-line` or `--fail-line`, and ends with 0 or 1.

## Local development
```bash
cd services/vcard-api
go run .
curl localhost:8080/healthz
```

From `api/`, `make build`, `make vet` and `make test` cover all services.

## Tracking
Umbrella issue: `dynolabs-io/vcard#1`.
