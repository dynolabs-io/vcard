// Sign in with Apple — optional. Lives entirely outside the
// device-bound code path so existing anonymous users keep working
// unchanged. When the user signs in we attach their cards via
// /v1/cards/claim, then keep the cards in sync via Authorization
// Bearer on every API call.

import * as SecureStore from 'expo-secure-store';
import * as AppleAuthentication from 'expo-apple-authentication';
import { Alert } from 'react-native';
import { api, ApiError, setAuthTokenProvider, type ConflictResolution, type User } from './api';
import { config } from './config';
import { getDeviceId } from './device';
import { mustBeReadable } from './disk';
import { connectLinkedIn } from './linkedin';
import { clearScans, listScans, pullServerScans, pushLocalScans, scansBelongTo, scansLeftBy } from './scans';
import { changeCard, deleteCard as deleteLocal, inTurn, listCards as listLocal, saveCard as saveLocal } from './storage';
import type { Card } from './types';

const TOKEN_KEY = 'dynolabs.session.token';
const USER_KEY  = 'dynolabs.session.user';
const DELETION_KEY = 'dynolabs.session.deletion';
/** Stands under DELETION_KEY when the server has deleted this account. '1': it was only asked to. With the id:
 *  if the mark stays behind, it must not clear the cards of whoever signs in next. */
const gone = () => `gone ${cachedUser?.id}`;

let cachedToken: string | null = null;
let cachedUser: User | null = null;
/** The deletion of this account was sent and the answer never came. It may have
 *  happened: then the server answers the next request with 401. */
let deletionOpen = false;
/** The last request to delete the account, until it is answered and this phone is cleaned up. */
let deleting: Promise<unknown> = Promise.resolve();
/** The last session the server refused: what heard it may still wait for `deleting`. */
let lastRefused: string | undefined;
/** The session of a deleted account, from the moment this phone is being cleaned up. */
let forgotten: string | null = null;
const subscribers = new Set<(s: AuthState) => void>();

export type AuthState = {
  token: string | null;
  user: User | null;
  signedIn: boolean;
};

function snapshot(): AuthState {
  return { token: cachedToken, user: cachedUser, signedIn: !!cachedToken };
}

function notify(): void {
  const s = snapshot();
  for (const fn of subscribers) {
    try { fn(s); } catch { /* never crash a subscriber */ }
  }
}

/** React hook-friendly subscription. */
export function subscribe(fn: (s: AuthState) => void): () => void {
  subscribers.add(fn);
  fn(snapshot());
  return () => { subscribers.delete(fn); };
}

export function getAuthSnapshot(): AuthState { return snapshot(); }

/** What was made in this session must not be published any more. */
export const accountDeleted = (token: string | null): boolean => !!token && token === forgotten;

/** Wire the token provider so all api.* calls send Authorization. */
export async function bootAuth(): Promise<void> {
  // Pull the persisted token + user (if any) into memory.
  try {
    cachedToken = await SecureStore.getItemAsync(TOKEN_KEY);
    const u = await SecureStore.getItemAsync(USER_KEY);
    cachedUser = u ? JSON.parse(u) : null;
    const mark = await SecureStore.getItemAsync(DELETION_KEY);
    deletionOpen = !!cachedToken && (mark === '1' || mark === gone());
    // The account is gone, and the phone could not be cleared: now, before anybody sees the rest.
    if (deletionOpen && mark !== '1') await forgetAccount().then(sayGone, sayNotCleared);
  } catch {
    cachedToken = null;
    cachedUser = null;
  }
  setAuthTokenProvider(
    async () => cachedToken,
    async rejected => {
      lastRefused = rejected;
      await deleting; // its answer tells whether the account is gone
      if (rejected === cachedToken) await sessionRefused();
    },
  );
  notify();
  // Ask now. If the account answers it was not deleted, and the mark must go: a
  // session that expires months later would erase this phone.
  // It says nothing about a deletion that was asked for after the question.
  const last = deleting;
  if (deletionOpen) api.me().then(() => (deleting === last ? setDeletionOpen(false) : undefined)).catch(() => {});
}

let ending: Promise<void> | undefined;
/** The server no longer accepts the session. Requests that hear it together wait
 *  for the same clean-up: one that went on earlier would still find a card of the
 *  deleted account and send it again. */
function sessionRefused(): Promise<void> {
  return ending ??= endSession().finally(() => { ending = undefined; });
}

/** The server refuses a session that has ended (`exp`, in seconds) just like that of a deleted
 *  account. The clock of the phone may be wrong, so the last day counts as over. */
function hasEnded(session: string | null): boolean {
  try {
    const { exp } = JSON.parse(atob(session!.split('.')[1].replace(/-/g, '+').replace(/_/g, '/')));
    return Date.now() / 1000 > exp - 86_400;
  } catch {
    return false;
  }
}

async function endSession(): Promise<void> {
  if (!accountDeleted(cachedToken) && (!deletionOpen || hasEnded(cachedToken))) {
    // Only the session ends. The cards and scans stay on the phone: the account
    // may well exist, and a 401 is no order to erase anything.
    await scansLeftBy(cachedUser?.id ?? '');
    return leave();
  }
  await forgetAccount();
  sayGone();
}

const sayGone = () =>
  Alert.alert('Account deleted', 'Your account is deleted. Its cards and the contacts you scanned are now gone from this phone too.');

export const sayNotCleared = () =>
  Alert.alert('Account deleted', 'Your account is deleted. Its cards and the contacts you scanned could not all be removed from this phone. If the iPhone is full, free some space. Then close the app and open it again: it removes them then.');

async function setDeletionOpen(open: boolean): Promise<void> {
  deletionOpen = open;
  if (open) await SecureStore.setItemAsync(DELETION_KEY, '1');
  else await SecureStore.deleteItemAsync(DELETION_KEY);
}

export async function isAppleSignInAvailable(): Promise<boolean> {
  try { return config.appleSignIn && await AppleAuthentication.isAvailableAsync(); }
  catch { return false; }
}

/** Conflict pair surfaced to the user for resolution. The merge sheet
 *  iterates over these and emits a ConflictResolution per row. */
export type MergeConflict = {
  slug: string;
  local: Card;
  remote: Card;
};

/** Result of signInWithApple — caller routes the user to the merge
 *  sheet if conflicts.length > 0, otherwise just shows a brief toast. */
export type SignInResult = {
  user: User;
  /** Local cards that got attached to the user without conflict. */
  attachedCount: number;
  /** Server cards downloaded into local storage (different ids than
   *  any local card we had). */
  downloadedCount: number;
  /** Slug collisions where local and remote diverge — user must pick. */
  conflicts: MergeConflict[];
};

/** Drive the full SIWA → claim → sync flow. Returns the merge work the
 *  caller still has to do (conflicts), or null if the user cancelled. */
export async function signInWithApple(): Promise<SignInResult | null> {
  let credential;
  try {
    credential = await AppleAuthentication.signInAsync({
      requestedScopes: [
        AppleAuthentication.AppleAuthenticationScope.FULL_NAME,
        AppleAuthentication.AppleAuthenticationScope.EMAIL,
      ],
    });
  } catch (e: unknown) {
    // User cancel or system rejection — silently bail.
    const msg = (e as { message?: string })?.message || '';
    if ((e as { code?: string })?.code === 'ERR_REQUEST_CANCELED' || msg.includes('canceled')) {
      return null;
    }
    throw e;
  }
  const idToken = credential.identityToken;
  if (!idToken) throw new Error('Apple did not return an identityToken');

  // Apple ships fullName ONLY on the very first sign-in for a user; on
  // subsequent SIWA flows fullName comes back null. Pass it through so
  // the server can store it on first login.
  const name = credential.fullName
    ? [credential.fullName.givenName, credential.fullName.familyName].filter(Boolean).join(' ')
    : undefined;
  const auth = await api.appleSignIn(idToken, name, credential.email || undefined);

  const local = await listLocal();
  mustBeReadable(); // or nobody would hear that a card differs from the one on the server
  await setDeletionOpen(false).catch(() => {}); // a mark that stayed behind would be this session's
  await SecureStore.setItemAsync(TOKEN_KEY, auth.token);
  await SecureStore.setItemAsync(USER_KEY, JSON.stringify(auth.user));
  cachedToken = auth.token;
  cachedUser = auth.user;
  notify();

  // Run claim + merge.
  const did = await getDeviceId();
  const r = await api.claim(did, []);
  const userCards = r.userCards || [];
  const claimed = r.claimed || [];

  const conflicts: MergeConflict[] = [];
  const downloads: Card[] = [];

  for (const remote of userCards) {
    if (!remote.slug) continue;
    const matchingLocal = local.find(l => l.slug === remote.slug);
    if (!matchingLocal) {
      downloads.push(remote);
      continue;
    }
    if (matchingLocal.id === remote.id) {
      await saveRemote(remote);
      continue;
    }
    if (cardsEqual(matchingLocal, remote)) {
      await saveRemote(remote);
      continue;
    }
    conflicts.push({ slug: remote.slug, local: matchingLocal, remote });
  }

  for (const d of downloads) await saveRemote(d);

  try { await pushLocalScans(); } catch {}
  try { await pullServerScans(); } catch {}

  return {
    user: auth.user,
    attachedCount: claimed.length,
    downloadedCount: downloads.length,
    conflicts,
  };
}

/** Apply user's per-conflict choices: ship to server, persist locally. */
export async function applyMergeResolutions(resolutions: ConflictResolution[]): Promise<void> {
  const did = await getDeviceId();
  const r = await api.claim(did, resolutions);
  // Where this phone's version was chosen, that is now the card.
  const mine = new Set(resolutions.filter(x => x.winner === 'local').map(x => x.slug));
  for (const c of (r.userCards || [])) {
    if (!cachedToken || accountDeleted(cachedToken)) break; // the account may be gone since the server was asked
    await (mine.has(c.slug ?? '') ? saveLocal(c) : saveRemote(c));
  }
  // For "both" winners the server has a NEW slug; the old local card
  // (still in storage) is left alone — it stays as an anonymous backup.
  // The new slugged card from r.resolved is already in r.userCards.
  notify();
}

/** Sign in via LinkedIn — mirrors signInWithApple. Runs the OAuth flow,
 *  posts the profile to /v1/auth/linkedin to obtain a session token,
 *  persists token + user, runs claim/merge like Apple flow. */
export async function signInWithLinkedIn(): Promise<SignInResult | null> {
  const li = await connectLinkedIn();
  if (!li.ok) {
    if (li.reason === 'cancel') return null;
    throw new Error(li.message || 'LinkedIn sign in failed');
  }
  if (!li.profile.assertion) throw new Error('LinkedIn sign in is unavailable right now');
  const auth = await api.linkedInSignIn(li.profile.assertion);

  const local = await listLocal();
  mustBeReadable(); // or nobody would hear that a card differs from the one on the server
  await setDeletionOpen(false).catch(() => {}); // a mark that stayed behind would be this session's
  await SecureStore.setItemAsync(TOKEN_KEY, auth.token);
  await SecureStore.setItemAsync(USER_KEY, JSON.stringify(auth.user));
  cachedToken = auth.token;
  cachedUser = auth.user;
  notify();

  // Claim + merge — same flow as Apple. Note: server may return nil
  // slices as JSON null when claimed/resolved/userCards are empty —
  // coalesce defensively or `.length` blows up.
  const did = await getDeviceId();
  const r = await api.claim(did, []);
  const userCards = r.userCards || [];
  const claimed = r.claimed || [];
  const conflicts: MergeConflict[] = [];
  const downloads: Card[] = [];
  for (const remote of userCards) {
    if (!remote.slug) continue;
    const matchingLocal = local.find(l => l.slug === remote.slug);
    if (!matchingLocal) { downloads.push(remote); continue; }
    if (matchingLocal.id === remote.id) { await saveRemote(remote); continue; }
    if (cardsEqual(matchingLocal, remote)) { await saveRemote(remote); continue; }
    conflicts.push({ slug: remote.slug, local: matchingLocal, remote });
  }
  for (const d of downloads) await saveRemote(d);
  try { await pushLocalScans(); } catch {}
  try { await pullServerScans(); } catch {}

  return {
    user: auth.user,
    attachedCount: claimed.length,
    downloadedCount: downloads.length,
    conflicts,
  };
}

/** The user has asked to delete the account, whatever came of it. What was made in it and never
 *  sent must not be published by itself any more: the user has to save it once more. */
async function holdBack(): Promise<void> {
  for (const { id } of await listLocal()) {
    await changeCard(id, c => (c.slug || c.refused ? undefined : { ...c, refused: 'You asked us to delete the account it was made in.' }));
  }
}

/** The user signs out. If the server has deleted the account, what could not be cleared goes first:
 *  afterwards nobody would know any more whose it is. */
export const signOut = (): Promise<void> => (accountDeleted(cachedToken) ? forgetAccount().then(sayGone) : leave());

async function leave(): Promise<void> {
  // First, while it is known who that was: the next one to sign in is somebody else.
  if (cachedToken) await scansBelongTo(cachedUser?.id ?? '').catch(() => {});
  if (deletionOpen) await holdBack();
  mustBeReadable(); // or the next one to sign in would send what those two did not see
  try {
    await SecureStore.deleteItemAsync(TOKEN_KEY);
    await SecureStore.deleteItemAsync(USER_KEY);
    await SecureStore.deleteItemAsync(DELETION_KEY);
  } catch { /* ignore */ }
  cachedToken = null;
  cachedUser = null;
  deletionOpen = false;
  notify();
}

/** Delete the account on the server, then its cards and all scanned contacts
 *  on this device. Throws if the server call fails, leaving the user signed in
 *  so they can retry (unless the session itself was refused). */
export function deleteAccount(): Promise<void> {
  const done = askForDeletion();
  deleting = done.catch(() => {});
  return done;
}

async function askForDeletion(): Promise<void> {
  // What cannot be read could not be cleared either. So it is looked at before anything is asked for.
  await Promise.all([listLocal(), listScans(), getDeviceId()]);
  mustBeReadable();
  const session = cachedToken;
  if (!session) { // the user was signed out while being asked
    await holdBack().catch(() => {});
    throw new ApiError(401, null, 'signed out');
  }
  if (accountDeleted(session)) return forgetAccount(); // the server has done it, only the phone is not cleared
  // Stored before the request: the app may be closed before the answer.
  await SecureStore.setItemAsync(DELETION_KEY, '1').catch(() => {});
  try {
    await api.deleteAccount();
  } catch (e) {
    await holdBack().catch(() => {});
    const unauthorized = e instanceof ApiError && e.status === 401;
    if (!unauthorized) await setDeletionOpen(true).catch(() => {});
    // Only the session was refused. If the sign-out fails now, the next start must not take that for a deletion.
    else if (!deletionOpen) await setDeletionOpen(false).catch(() => {});
    // The session has ended meanwhile. What stayed would be the mark of the next one.
    if (cachedToken !== session) await setDeletionOpen(false).catch(() => {});
    // Another request may have heard it: that is as good as an answer.
    if (!unauthorized && lastRefused !== session) throw e;
    if (cachedToken === session) await sessionRefused();
    if (accountDeleted(session)) return; // by this request or an earlier one
    throw unauthorized ? e : new ApiError(401, null, 'the session was refused');
  }
  await forgetAccount();
}

/** The account is gone: so are its session, its cards and all scans on this phone. */
async function forgetAccount(): Promise<void> {
  forgotten = cachedToken;
  // If something cannot be cleared, the next start goes on here, or signing out.
  await SecureStore.setItemAsync(DELETION_KEY, gone()).catch(() => {});
  for (const c of await inTurn(listLocal)) { // with the card that is being stored
    // No slug: made in this account but never sent. Kept, it would be sent later.
    if (c.userId || !c.slug) await deleteLocal(c.id);
  }
  await clearScans();
  await leave();
}

/** Take the server's card, but not over an edit of the same card that the server has not
 *  answered (`unsent`), nor over a picture that has not gone up: they go with the next Save. */
async function saveRemote(remote: Card): Promise<void> {
  const here = await changeCard(remote.id, now => {
    const card = now.unsent ? { ...now, userId: remote.userId } : { ...remote };
    for (const field of ['photoUrl', 'brandLogoUrl'] as const) {
      card[field] = now[field]?.startsWith('file:') || now.unsent?.includes(field) ? now[field] : remote[field];
    }
    return card;
  });
  // The account may be gone since the server was asked.
  if (!here && cachedToken && !accountDeleted(cachedToken)) await saveLocal(remote);
}

function cardsEqual(a: Card, b: Card): boolean {
  return (
    a.name === b.name &&
    a.label === b.label &&
    (a.title || '') === (b.title || '') &&
    (a.company || '') === (b.company || '') &&
    JSON.stringify(a.emails || []) === JSON.stringify(b.emails || []) &&
    JSON.stringify(a.phones || []) === JSON.stringify(b.phones || []) &&
    JSON.stringify(a.socials || []) === JSON.stringify(b.socials || []) &&
    (a.photoUrl || '') === (b.photoUrl || '') &&
    (a.brandLogoUrl || '') === (b.brandLogoUrl || '') &&
    a.template === b.template &&
    (a.customColor || '') === (b.customColor || '')
  );
}
