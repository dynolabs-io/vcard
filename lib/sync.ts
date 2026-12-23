// Bridge between vcard-api and local storage. Local-first: writes go to
// AsyncStorage so the app works offline; on every successful API call
// we refresh the local cache.

import { api, ApiError } from './api';
import { getDeviceId } from './device';
import { uploadPhoto } from './photo';
import { getCard, listCards as listLocal, saveCard as saveLocal, deleteCard as deleteLocal } from './storage';
import { postCrash } from './telemetry';
import type { Card } from './types';

export async function listCardsRemoteOrLocal(): Promise<{ cards: Card[]; source: 'remote' | 'local' }> {
  // ALWAYS start from local cards so an offline-created card (saved when
  // the API was unreachable) doesn't disappear once the API comes back.
  // Then merge any new server cards that we don't already have locally.
  const local = await listLocal();
  let remote: Card[];
  try {
    remote = await api.listCards();
  } catch {
    return { cards: local, source: 'local' };
  }
  const localIds = new Set(local.map(c => c.id));
  const unknown = remote.filter(c => !localIds.has(c.id));

  // A card without a slug never reached the server, or the answer got lost.
  // In the second case the server has its twin: take that, else send the card.
  for (const { id } of local.filter(c => !c.slug)) {
    const card = await getCard(id); // it may have changed since
    if (!card || card.slug) continue;
    const twin = unknown.findIndex(r => sameDetails(r, card));
    let saved: Card;
    if (twin >= 0) {
      [saved] = unknown.splice(twin, 1);
      sent.set(id, Promise.resolve(saved));
      await replaceLocal(id, saved);
    } else {
      saved = await send(card);
    }
    if (saved.slug) await sendPictures(saved, card);
  }
  for (const c of unknown) await saveLocal(c);
  return { cards: await listLocal(), source: 'remote' };
}

export async function createCardSynced(input: Card): Promise<Card> {
  // ALWAYS save locally first so the user sees something even if the
  // API is unreachable. Generate a stable id if the input doesn't have
  // one (emptyCard sets id=''). A card the server did not take is sent
  // again when the Cards tab opens.
  const card: Card = { ...input, id: input.id || freshId(), createdAt: Date.now(), updatedAt: Date.now() };
  await saveLocal(card);
  return send(card);
}

/** Cards on their way to the server, by the id they had on this phone. */
const sent = new Map<string, Promise<Card>>();

/** Put a card of this phone on the server: once, also when two callers ask.
 *  Gives the card back as it was if the server did not take it. */
function send(card: Card): Promise<Card> {
  let answer = sent.get(card.id);
  if (!answer) {
    answer = create(card).catch(() => { sent.delete(card.id); return card; });
    sent.set(card.id, answer);
  }
  return answer;
}

async function create(card: Card): Promise<Card> {
  const body = {
    ...card,
    id: undefined as unknown as string, // the server gives id and slug
    slug: undefined,
    deviceId: await getDeviceId(),
  };
  // 401: the account behind the session is gone and the app has just signed
  // itself out. The card then belongs to this device, like any other.
  const saved = await api.createCard(body).catch(e => {
    if (e instanceof ApiError && e.status === 401) return api.createCard(body);
    throw e;
  });
  await replaceLocal(card.id, saved);
  return saved;
}

async function replaceLocal(localId: string, saved: Card): Promise<void> {
  await deleteLocal(localId);
  await saveLocal(saved);
}

/** The card as the server knows it, for a screen that opened it before it was sent. */
async function current(card: Card): Promise<Card> {
  const saved = card.slug ? undefined : await sent.get(card.id);
  return saved?.slug ? { ...card, id: saved.id, slug: saved.slug } : card;
}

/** Upload the pictures a new card still has as files. They are stored under its
 *  slug, so they follow the card. Never throws: the card exists, and a second
 *  Save would make another one. Returns a notice as updateCardSynced does. */
export async function sendPictures(saved: Card, { photoUrl, brandLogoUrl }: Card): Promise<string | undefined> {
  const files: Partial<Card> = {
    ...(photoUrl?.startsWith('file:') && { photoUrl }),
    ...(brandLogoUrl?.startsWith('file:') && { brandLogoUrl }),
  };
  if (Object.keys(files).length === 0) return undefined;
  return updateCardSynced({ ...saved, ...files }).catch((e: Error) => e.message);
}

/** Save an edit here and on the server. Throws, with words for the user, when
 *  the server refuses it: then nothing has changed on this phone either.
 *  Returns a notice when the card is saved but others do not see all of it. */
export async function updateCardSynced(edited: Card): Promise<string | undefined> {
  const next = await current(edited);
  // Not on the server yet: it goes there when the Cards tab opens.
  if (!next.slug) { await saveLocal(next); return undefined; }

  const kept: Partial<Card> = {}; // pictures that could not be uploaded
  const card = { ...next };
  for (const [field, slug] of [['photoUrl', next.slug], ['brandLogoUrl', `${next.slug}-brand`]] as const) {
    const uri = next[field];
    if (!uri?.startsWith('file:')) continue;
    try { card[field] = await uploadPhoto(slug, uri); }
    catch { kept[field] = uri; }
  }

  const { id, deviceId, ...patch } = card;
  void deviceId;
  try {
    await saveLocal({ ...(await api.updateCard(id, patch)), ...kept });
  } catch (e) {
    void postCrash({ where: 'edit-card-patch', error: String(e), cardId: id });
    if (e instanceof ApiError && e.status < 500) throw new Error(refusal(e));
    await saveLocal(card);
    return 'The server did not answer, so others still see the old card. Your change is on this phone: save the card again later.';
  }
  return Object.keys(kept).length > 0
    ? 'The picture could not be uploaded, so others do not see it yet. Save the card again later.'
    : undefined;
}

/** Delete a card everywhere. Throws, with words for the user, when the server
 *  did not do it: the card is then still public, so it stays on this phone. */
export async function deleteCardSynced(opened: Card): Promise<void> {
  const card = await current(opened);
  if (card.slug) {
    try {
      await api.deleteCard(card.id);
    } catch (e) {
      const gone = e instanceof ApiError && e.status === 404;
      if (!gone) throw new Error(refusal(e));
    }
  }
  await deleteLocal(card.id);
}

function refusal(e: unknown): string {
  switch (e instanceof ApiError ? e.status : 0) {
    case 401: return 'You have been signed out. Sign in again on the Account tab, then repeat this.';
    case 403: return 'This card belongs to another account or phone. Sign in with the account that owns it, then repeat this.';
    case 404: return 'This card no longer exists on the server.';
    case 400: return 'The server did not accept these details.';
    default: return 'The server did not answer. Check your connection and try again.';
  }
}

function sameDetails(a: Card, b: Card): boolean {
  const details = (c: Card) => JSON.stringify([
    c.name, c.label || 'Work', c.title || '', c.company || '', c.emails ?? [], c.phones ?? [],
    (c.socials ?? []).map(s => [s.kind, s.url]),
  ]);
  return details(a) === details(b);
}

function freshId(): string {
  const bytes = new Uint8Array(16);
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(bytes);
  } else {
    for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256);
  }
  const hex = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('');
  return `local-${hex.slice(0, 8)}-${hex.slice(8, 16)}`;
}
