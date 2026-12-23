# ADR 0004 — vCard keeps its own sign-in for now

**Status**: Accepted by the lead session of this repository, 23 December 2026
**Date**: 2026-12-23

## Context

The platform that vCard runs on has one supported way to sign users in: Keycloak, over OIDC. vCard is older than that rule and does it itself:

- **Apple.** The app gets an identity token from iOS. `vcard-api` checks it against Apple's public keys.
- **LinkedIn.** `linkedin-oauth` runs the code exchange and signs what it learned. `vcard-api` accepts only that signed assertion.
- **Session.** `vcard-api` then issues its own token (HS256, key `VCARD_HMAC_SECRET`), valid for 365 days. The app keeps it in the Keychain.
- **Sign-ins in progress.** `linkedin-oauth` keeps their state in memory, for at most ten minutes. This works with one replica only.

A move to Keycloak cannot happen on the server alone. The app talks to these endpoints and stores this token, so the move needs an app release, and older apps stay in use after it. Besides, the app uses Apple's native sign-in sheet, not a web page. Whether and how Keycloak can exchange the native Apple token for a session of its own has not been checked.

## Decision

vCard keeps its own sign-in: Apple and LinkedIn, its own tokens valid for 365 days, and `linkedin-oauth` with one replica.

This is an exception for what exists. No further provider and no second kind of token is added to it.

**What ends it:** the move to the platform's Keycloak. It needs both:

1. A checked way to exchange Apple's native identity token at Keycloak, shown to work with a real token from a device.
2. An app release that signs in through Keycloak, with a time in which the server accepts both kinds of session, so that nobody loses the cards of an account.

## Consequences

**Positive**:
- The repaired sign-in can be released without waiting for the move.
- No user has to sign in again now.

**Negative**:
- A session cannot be ended one by one. A token stays valid for up to 365 days, unless its account is deleted (each request looks the account up) or `VCARD_HMAC_SECRET` is changed, which signs everyone out.
- `linkedin-oauth` must stay at one replica. A restart loses the LinkedIn sign-ins that are in progress; those users have to start again. More replicas would first need the state in a shared store.
- vCard maintains security code of its own: the check of Apple's tokens, the LinkedIn exchange and the session tokens.
- No single sign-on with other products on the platform.

## Receipts

- [`SECURITY.md`](../SECURITY.md) "Identity": how each path is verified today.
- `Verifier` in `api/services/vcard-api/auth`: Apple's token and the session token.
- `stateStore` in `api/services/linkedin-oauth`: the sign-ins in progress.
- `api/shared/assertion`: the signed statement between the two services.
