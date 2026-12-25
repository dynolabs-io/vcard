// API client for api.dynolabs.io. Thin wrapper — services return their own
// JSON shapes; we just centralize the base URL and JSON handling.
//
// Every request uses an AbortController-backed timeout so a stalled
// network never hangs the UI (the v1 incident was Save-card spinning
// forever because fetch had no timeout).
//
// The session token (issued by /v1/auth/apple after Sign in with Apple)
// is plumbed through getAuthToken() — callers can swap the function (set
// from app/_layout via setAuthTokenProvider) so we don't have to thread
// auth state through every request manually.

import { config } from './config';
import { getDeviceId } from './device';
import type { Card } from './types';

const DEFAULT_TIMEOUT_MS = 6000;

export class ApiError extends Error {
  constructor(public status: number, public body: unknown, message: string) {
    super(message);
  }
}

/** Our server knows the request, and what it is about is not there any more. An older server
 *  that does not know the request answers 404 too, but without a word of ours. */
export const isGone = (e: unknown): boolean =>
  e instanceof ApiError && e.status === 404 && !!(e.body as { error?: string } | null)?.error;

export class TimeoutError extends Error {
  constructor() { super('request timed out'); }
}

// Auth token provider — set once at app boot, when the stored session has been
// read. A request made before that waits: the Cards tab is on the screen first,
// and without the session the server would show it an anonymous phone's cards.
let booted!: () => void;
export const boot = new Promise<void>(done => { booted = done; });
let authTokenProvider: () => Promise<string | null> = () => boot.then(() => authTokenProvider());
let onTokenRejected: (token: string) => Promise<void> = async () => {};
/** `rejected` hears about a token the server no longer accepts (401): it has
 *  expired, or its account was deleted. */
export function setAuthTokenProvider(
  fn: () => Promise<string | null>,
  rejected: (token: string) => Promise<void>,
): void {
  authTokenProvider = fn;
  onTokenRejected = rejected;
  booted();
}

/** A card as the server takes it. A picture needs an https address; one that is
 *  still a file on this phone is left out. null (removed) goes through. The two
 *  times are the server's own: this phone keeps them as numbers, and the server
 *  refuses the whole card for that. */
function cardJSON(body: unknown): string {
  return JSON.stringify(body, (key, value) => {
    if (key === 'createdAt' || key === 'updatedAt') return undefined;
    if ((key === 'photoUrl' || key === 'brandLogoUrl') && typeof value === 'string' && !value.startsWith('https:')) return undefined;
    return value;
  });
}

/** Proof of who is calling: the session when signed in, and the device id,
 *  which is what owns a card nobody has claimed yet. Without these the
 *  server refuses to change a card or its photos. */
export async function ownerHeaders(): Promise<Record<string, string>> {
  const token = await authTokenProvider();
  return {
    'X-Device-Id': await getDeviceId(),
    ...(token ? { Authorization: `Bearer ${token}` } : {}),
  };
}

async function request<T>(path: string, init: RequestInit = {}, timeoutMs = DEFAULT_TIMEOUT_MS, tellRejected = true): Promise<T> {
  const url = `${config.apiBase}${path.startsWith('/') ? path : `/${path}`}`;
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    const owner = await ownerHeaders();
    const res = await fetch(url, {
      ...init,
      signal: ctrl.signal,
      headers: {
        'Content-Type': 'application/json',
        ...owner,
        ...(init.headers ?? {}),
      },
    });
    const text = await res.text();
    let body: unknown;
    try { body = text ? JSON.parse(text) : null; } catch { body = text; }
    if (res.status === 401 && owner.Authorization && tellRejected) {
      await onTokenRejected(owner.Authorization.slice('Bearer '.length));
    }
    if (!res.ok) throw new ApiError(res.status, body, `${res.status} ${url}`);
    return body as T;
  } catch (err: unknown) {
    if ((err as { name?: string })?.name === 'AbortError') throw new TimeoutError();
    throw err;
  } finally {
    clearTimeout(timer);
  }
}

export type Social = { kind: string; url: string };
export type User = { id: string; name?: string; email?: string };
export type AuthResponse = { token: string; user: User };

export type ConflictResolution = {
  slug: string;
  winner: 'local' | 'remote' | 'both';
  local?: Card;
};

export type ClaimResponse = {
  claimed: string[];
  resolved: Card[];
  userCards: Card[];
};

export type ServerScan = {
  id: string;
  targetSlug: string;
  notes?: string;
  tags: string[];
  lat?: number;
  lon?: number;
  placeName?: string;
  eventName?: string;
  reveal?: boolean;
  scannedAt: string;
  createdAt: string;
  updatedAt: string;
};

export type InboxSummary = {
  totalScans: number;
  last7Days: number;
  last30Days: number;
  uniqueUsers: number;
};

// ReachStats is the per-card analytics aggregation from vcard-api's
// /v1/inbox/reach endpoint (TBD-V08). Three intent levels stay separate:
//   profile = page view (low intent)
//   vcf     = contact file asked for, by the online QR code or "Save to Contacts" (medium intent)
//   pkpass  = Wallet pass asked for, also by the owner and by Wallet to update it (highest intent)
export type ReachStats = {
  slug: string;
  totals: { profile: number; vcf: number; pkpass: number };
  byDay: { date: string; profile: number; vcf: number; pkpass: number }[];
  uaFamily: Record<string, number>;
};

export type Lead = {
  id: string;
  targetSlug: string;
  fromName?: string;
  fromEmail?: string;
  fromPhone?: string;
  message?: string;
  createdAt: string;
  /** What the sender wrote may be offensive. Not from an older server, here and below. */
  offensive?: boolean;
};

export type RevealedScanner = {
  /** The scan. Not from a server that does not take reports yet. */
  id?: string;
  userId: string;
  name?: string;
  email?: string;
  targetSlug: string;
  placeName?: string;
  eventName?: string;
  scannedAt: string;
  offensive?: boolean;
};

/** An older server tells the ids only. */
export type BlockedPerson = { userId: string; name?: string; blockedAt?: string; offensive?: boolean };

export const api = {
  healthz: () => request<{ status: string; service: string; version: string; time: string }>('/healthz'),
  createCard: (card: Partial<Card> & { name: string; deviceId: string }) =>
    request<Card>('/v1/cards', { method: 'POST', body: cardJSON(card) }),
  /** The cards of this device and of the signed-in user (see ownerHeaders). */
  listCards: () => request<Card[]>('/v1/cards'),
  getCard: (id: string) =>
    request<Card>(`/v1/cards/${encodeURIComponent(id)}`),
  /** Public lookup by slug — no auth, used by the Scanned tab to
   *  refresh saved snapshots with the card owner's latest data. */
  publicCard: (slug: string) =>
    request<Card>(`/v1/c/${encodeURIComponent(slug)}`),
  updateCard: (id: string, patch: Partial<Card>) =>
    request<Card>(`/v1/cards/${encodeURIComponent(id)}`, { method: 'PATCH', body: cardJSON(patch) }),
  deleteCard: (id: string) =>
    request<null>(`/v1/cards/${encodeURIComponent(id)}`, { method: 'DELETE' }, 20_000),

  // Auth.
  appleSignIn: (identityToken: string, name?: string, email?: string) =>
    request<AuthResponse>('/v1/auth/apple', {
      method: 'POST',
      body: JSON.stringify({ identityToken, name, email }),
    }, 10_000),
  linkedInSignIn: (assertion: string) =>
    request<AuthResponse>('/v1/auth/linkedin', {
      method: 'POST',
      body: JSON.stringify({ assertion }),
    }, 10_000),
  me: () => request<User>('/v1/users/me'),
  /** Erases the account and everything the server holds for it. The caller deals
   *  with a refused session: every other refused request waits for this one. */
  deleteAccount: () =>
    request<null>('/v1/users/me', { method: 'DELETE' }, 20_000, false),

  // LinkedIn-vanity → person+company enrichment via the iogrid
  // residential SOCKS5+TLS proxy (server-side). Apollo path was
  // removed 2026-05-21 — this is the only enrichment endpoint now.
  // Returns empty fields when the backend can't enrich (iogrid env
  // unset, no provider daemon online, LinkedIn non-200, etc) — caller
  // must handle empty values gracefully.
  enrichLinkedin: (vanity: string) =>
    request<{
      title?: string;
      company?: string;
      companyDomain?: string;
      linkedinUrl?: string;
      photoUrl?: string;
    }>('/v1/enrich/linkedin', {
      method: 'POST',
      body: JSON.stringify({ vanity }),
    }, 20_000),

  // Claim / merge — attach the given device_id's anonymous cards to
  // the signed-in user, apply per-conflict resolutions, return final
  // user-owned list. Caller must already be signed in (Authorization
  // header is set by setAuthTokenProvider).
  claim: (deviceId: string, conflicts?: ConflictResolution[], tellRejected = true) =>
    request<ClaimResponse>('/v1/cards/claim', {
      method: 'POST',
      body: cardJSON({ deviceId, conflicts: conflicts ?? [] }),
    }, 15_000, tellRejected),

  // Rolodex (scans) — all require signed-in auth, used by lib/scans.ts.
  scansCreate: (s: Partial<ServerScan> & { targetSlug: string }) =>
    request<ServerScan>('/v1/scans', { method: 'POST', body: JSON.stringify(s) }),
  scansList: () => request<ServerScan[]>('/v1/scans'),
  /** `seen` is the updatedAt of the copy that `patch` comes from: 412 if there is a newer one. */
  scansUpdate: (id: string, patch: Partial<ServerScan>, seen?: string) =>
    request<ServerScan>(`/v1/scans/${encodeURIComponent(id)}`, {
      method: 'PATCH', body: JSON.stringify(patch), headers: seen ? { 'If-Match': `"${seen}"` } : {},
    }),
  scansDelete: (id: string) =>
    request<null>(`/v1/scans/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  scansInbox: () => request<InboxSummary>('/v1/scans/inbox'),

  // Per-card reach analytics — TBD-V08 (#15). Returns totals + byDay
  // + uaFamily aggregations over scan_events for the named slug.
  // Owner-scoped: server returns 403 if the slug doesn't belong to
  // the authed user. days defaults to 30, clamped 1..90.
  inboxReach: (slug: string, days?: number) => {
    const q = days ? `?slug=${encodeURIComponent(slug)}&days=${days}` : `?slug=${encodeURIComponent(slug)}`;
    return request<ReachStats>(`/v1/inbox/reach${q}`);
  },

  // Leads — visitors who used the form "Want them to call you back?" on a card
  // owner's public web profile (dynolabs.io/c/<slug>).
  leadsList: () => request<Lead[]>('/v1/leads'),
  leadsDelete: (id: string) =>
    request<null>(`/v1/leads/${encodeURIComponent(id)}`, { method: 'DELETE' }),

  /** Tells the operator about a lead or a connection (the id of the scan). The server keeps
   *  a copy, and takes the lead out of the Inbox. */
  report: (kind: 'lead' | 'connection', id?: string) =>
    request<null>('/v1/reports', { method: 'POST', body: JSON.stringify({ kind, id }) }),

  // Connections — scanners who scanned my cards AND opted in to reveal.
  connectionsList: () => request<RevealedScanner[]>('/v1/scans/connections'),

  // Block list — owner-side privacy control.
  blocksList: () => request<{ blocked: string[]; people?: BlockedPerson[] }>('/v1/blocks'),
  blockUser: (userId: string) =>
    request<null>('/v1/blocks', { method: 'POST', body: JSON.stringify({ userId }) }),
  unblockUser: (userId: string) =>
    request<null>(`/v1/blocks/${encodeURIComponent(userId)}`, { method: 'DELETE' }),

  /** URL the app opens to download a signed .pkpass for a slug.
   *  iOS sees the application/vnd.apple.pkpass content-type and shows
   *  the native "Add to Apple Wallet" sheet. */
  applePassUrl: (slug: string, mode: 'offline' | 'online' = 'online') =>
    `${config.apiBase}/pass/apple?slug=${encodeURIComponent(slug)}&mode=${mode}`,
};

/** Shareable web-profile URL for a card. */
export function profileUrl(slug: string): string {
  return `${config.webBase}/c/${slug}`;
}

const CARD_LINK = new RegExp(
  `(?:^|[\\s:])(?:${[`${config.webBase}/c/`, `${config.apiBase}/v/`]
    .map(base => base.replace(/^https?/, 'https?').replace(/\./g, '\\.')).join('|')})([a-z2-9-]+)(?![^\\s/?#])`, 'i',
);

/** The code of the card whose address this text is or has in it: its page, or the
 *  link of its QR code. '' if there is none; the same path elsewhere is not ours. */
export function slugIn(text: string): string {
  return CARD_LINK.exec(text)?.[1] ?? '';
}
