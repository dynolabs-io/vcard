# ADR 0005 — The app no longer looks up title and company on LinkedIn

**Status**: Accepted
**Date**: 2026-12-30

## Context

After "Import from LinkedIn" the app asked "Fill in title and company?" and wanted the link of the user's LinkedIn profile ([ADR 0003](0003-linkedin-vanity-via-url-prompt.md)). The server then read the public profile page through iogrid ([ADR 0002](0002-drop-apollo-iogrid-only.md)).

- iogrid has switched that route off since 26 December 2026. The question still came, and title and company stayed empty.
- The app stores ask for proof that the other service permits such reading. We have none from LinkedIn.
- Without the look-up the question gives the user nothing: title, company and the LinkedIn link are fields of the same form.

## Decision

The question and the call `api.enrichLinkedin` leave the app. The import fills in name, e-mail address and photo, which LinkedIn itself hands over after the sign-in. The user types title and company.

`POST /v1/enrich/linkedin` stays on the server for the builds that still call it. It goes when none of them is in use any more.

## Consequences

- One dialog less, and nothing is promised that does not happen.
- No request to LinkedIn on behalf of a user of the new build, except the sign-in and the photo.
- Who wants title and company filled in automatically needs a source that permits it, and a new ADR.

## Receipts

- `components/CardForm.tsx`, `lib/api.ts`, `lib/linkedin.ts` in the commit that adds this file.
