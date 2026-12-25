// Sign in with Apple — optional. Lives entirely outside the
// device-bound code path so existing anonymous users keep working
// unchanged. When the user signs in we attach their cards via
// /v1/cards/claim, then keep the cards in sync via Authorization
// Bearer on every API call.

import * as SecureStore from 'expo-secure-store';
import * as AppleAuthentication from 'expo-apple-authentication';
import { Alert } from 'react-native';
import { api, ApiError, setAuthTokenProvider, type AuthResponse, type ConflictResolution, type User } from './api';
import { config } from './config';
import { getDeviceId } from './device';
import { mustBeReadable, UnreadableError } from './disk';
import { connectLinkedIn } from './linkedin';
import { clearScans, listScans, pullServerScans, pushLocalScans, scansBelongTo, scansLeftBy } from './scans';
import { changeCard, deleteCard as deleteLocal, inTurn, listCards as listLocal, saveCard as saveLocal } from './storage';
import { refusal, sameDetails } from './sync';
import type { Card } from './types';

const PICTURES = ['photoUrl', 'brandLogoUrl'] as const;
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

/** A card of this phone and one of the account that have the same link and are not the same card: the phone's
 *  is not on the server. `local` is the phone's version as it would become the account's: a picture that is
 *  missing here, and that nobody removed here, is the account's. */
export type MergeConflict = {
  slug: string;
  local: Card;
  remote: Card;
};

/** Drive the full SIWA → claim → sync flow. Returns what the user still has to
 *  choose: the caller leads to app/merge.tsx. Nothing if the user cancelled. */
export async function signInWithApple(): Promise<MergeConflict[]> {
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
      return [];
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
  return enter(await api.appleSignIn(idToken, name, credential.email || undefined));
}

/** Sign in via LinkedIn, the same way: runs the OAuth flow and posts the
 *  profile to /v1/auth/linkedin to obtain a session token. */
export async function signInWithLinkedIn(): Promise<MergeConflict[]> {
  const li = await connectLinkedIn();
  if (!li.ok) {
    if (li.reason === 'cancel') return [];
    throw new Error(li.message || 'LinkedIn sign in failed');
  }
  if (!li.profile.assertion) throw new Error('LinkedIn sign in is unavailable right now');
  return enter(await api.linkedInSignIn(li.profile.assertion));
}

/** Keep the session, attach the cards of this phone to the account and bring the account's here. */
async function enter(auth: AuthResponse): Promise<MergeConflict[]> {
  await listLocal();
  mustBeReadable(); // or nobody would hear that a card differs from the one on the server
  await setDeletionOpen(false).catch(() => {}); // a mark that stayed behind would be this session's
  await SecureStore.setItemAsync(TOKEN_KEY, auth.token);
  await SecureStore.setItemAsync(USER_KEY, JSON.stringify(auth.user));
  cachedToken = auth.token;
  cachedUser = auth.user;
  notify();

  const answer = await api.claim(await getDeviceId()).catch(e => {
    if (e instanceof ApiError && e.status === 401) throw e; // the session has ended already
    return undefined; // attachCards asks again
  });
  const conflicts = await takeCards(answer?.userCards || []);
  try { await pushLocalScans(); } catch {}
  try { await pullServerScans(); } catch {}
  return conflicts;
}

/** The sign-in attaches the cards of this phone to the account. Its request may have got lost, or only the
 *  answer: then a card here has a link and no owner, and the server is asked once more. Not for the phone's
 *  version of a card of the account (see MergeConflict): that one waits for the user. Only the owner is
 *  written: the user may change or delete the card before the server answers. */
export async function attachCards(tellRejected = true): Promise<void> {
  const cards = await listLocal();
  const attached = new Set(cards.filter(c => c.userId).map(c => c.slug));
  if (!cachedToken || !cards.some(c => c.slug && !attached.has(c.slug))) return;
  const { userCards } = await api.claim(await getDeviceId(), [], tellRejected);
  for (const { id, userId } of userCards || []) {
    await changeCard(id, now => (now.userId ? undefined : { ...now, userId }));
  }
}

/** Bring the cards of the account here. Until the user has chosen, both versions of a conflict are on this phone. */
async function takeCards(userCards: Card[]): Promise<MergeConflict[]> {
  const cards = await listLocal();
  const conflicts: MergeConflict[] = [];
  for (const remote of userCards) {
    if (!remote.slug) continue;
    if (!await saveRemote(remote)) break;
    for (const here of cards) {
      if (here.slug !== remote.slug || here.id === remote.id) continue;
      const local = { ...here };
      for (const field of PICTURES) {
        if (!here[field] && !here.unsent?.includes(field)) local[field] = remote[field];
      }
      if (cardsEqual(local, remote)) await deleteLocal(here.id); // nothing to choose
      else conflicts.push({ slug: remote.slug, local, remote });
    }
  }
  return conflicts;
}

/** What the user has to choose now. Throws, with words for the user, if the server does not say what it has. */
export async function findConflicts(): Promise<MergeConflict[]> {
  return takeCards(await inWords(api.listCards()));
}

/** As far as this phone knows: how many choices are open, and whether all its cards are in the account. */
export async function syncState(): Promise<{ toChoose: number; synced: boolean }> {
  const cards = await listLocal();
  const own = cards.filter(c => c.slug && c.userId === cachedUser?.id);
  const mine = new Set(own.map(c => c.slug));
  return { toChoose: cards.filter(c => mine.has(c.slug)).length - mine.size, synced: own.length === cards.length };
}

/** Do what the user has chosen, on the server first. Throws, with words for the user, if the server has not
 *  done it: then both versions are still on this phone. */
export async function resolveConflict({ slug, local, remote }: MergeConflict, winner: ConflictResolution['winner']): Promise<void> {
  const did = await getDeviceId();
  const session = cachedToken;
  const card = await inWords((async () => {
    if (winner === 'both') {
      // The server makes a new card each time it is asked. If only its answer got lost, that card is there.
      // It has no picture where a new one waits here: a card that has one there is another card.
      const twin = (await api.listCards()).find(c => c.slug !== slug && sameDetails(c, local)
        && !PICTURES.some(field => isFile(local[field]) && c[field]));
      if (twin) return twin;
    }
    const sent = { ...local };
    // A new picture goes up later. Until then the account's card keeps its own, and a second card has none.
    for (const field of PICTURES) if (isFile(local[field])) sent[field] = winner === 'both' ? undefined : remote[field];
    const { resolved, userCards } = await api.claim(did, [{ slug, winner, local: sent }]);
    // The server answers 200 also when it could not do it, and then leaves the card out.
    const done = userCards?.find(c => c.id === resolved?.[0]?.id);
    if (!done) throw new ApiError(userCards?.some(c => c.slug === slug) ? 500 : 404, null, `not resolved: ${slug}`);
    return done;
  })()).catch(e => { if (!accountDeleted(session)) throw e; });
  if (!card || accountDeleted(session)) return; // the account is gone since the server was asked
  const files: Partial<Card> = Object.fromEntries(PICTURES.filter(f => isFile(local[f])).map(f => [f, local[f]]));
  if (winner === 'local') await saveLocal({ ...card, ...files });
  else if (!await saveRemote(card)) return;
  if (winner === 'both') await changeCard(card.id, now => ({ ...now, ...files }));
  await deleteLocal(local.id);
}

const isFile = (picture?: string | null) => !!picture?.startsWith('file:');

function inWords<T>(answer: Promise<T>): Promise<T> {
  return answer.catch(e => { throw e instanceof UnreadableError ? e : new Error(refusal(e)); });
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

/** A card could not be attached to the account, so its deletion was not asked for. */
export class NotAttachedError extends Error {}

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
  // Or a card that never got into the account would stay, here and for everybody who has its link.
  await attachCards(false).catch(async e => {
    if (e instanceof ApiError && e.status === 401) return; // the deletion hears the same, and knows what it means
    await holdBack().catch(() => {});
    // An earlier try may have worked, and what cannot be read has its own text.
    throw deletionOpen || e instanceof UnreadableError ? e : new NotAttachedError(String(e));
  });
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
  const cards = await inTurn(listLocal); // with the card that is being stored
  const links = new Set(cards.filter(c => c.userId && c.userId === cachedUser?.id).map(c => c.slug));
  for (const c of cards) {
    // No slug: made in this account but never sent. Kept, it would be sent later.
    // The link of a card of this account: the phone's version of that card (see MergeConflict). That of a card
    // of another account is the only copy, and its owner still has to choose.
    if (c.userId || !c.slug || links.has(c.slug)) await deleteLocal(c.id);
  }
  await clearScans();
  await leave();
}

/** Take the server's card, but not over an edit of the same card that the server has not
 *  answered (`unsent`), nor over a picture that has not gone up: they go with the next Save.
 *  false: the account may be gone since the server was asked, so the card is not kept. */
async function saveRemote(remote: Card): Promise<boolean> {
  const here = await changeCard(remote.id, now => {
    const card = now.unsent ? { ...now, userId: remote.userId } : { ...remote };
    for (const field of PICTURES) {
      card[field] = isFile(now[field]) || now.unsent?.includes(field) ? now[field] : remote[field];
    }
    return card;
  });
  if (here) return true;
  if (!cachedToken || accountDeleted(cachedToken)) return false;
  await saveLocal(remote);
  return true;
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
