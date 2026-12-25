// Bridge between vcard-api and local storage. Local-first: writes go to
// AsyncStorage so the app works offline; on every successful API call
// we refresh the local cache.

import { api, ApiError, boot } from './api';
import { accountDeleted, attachCards, getAuthSnapshot } from './auth';
import { getDeviceId } from './device';
import { mustBeReadable } from './disk';
import { uploadPhoto } from './photo';
import { changeCard, getCard, listCards as listLocal, saveCard as saveLocal, deleteCard as deleteLocal } from './storage';
import { postCrash } from './telemetry';
import type { Card } from './types';

/** The pictures of a card, and what follows the slug in their address. */
const PICTURES = [['photoUrl', ''], ['brandLogoUrl', '-brand']] as const;

/** `notice`: words for the user about cards the server has just refused. */
export async function listCardsRemoteOrLocal(): Promise<{ cards: Card[]; source: 'remote' | 'local'; notice?: string }> {
  // ALWAYS start from local cards so an offline-created card (saved when
  // the API was unreachable) doesn't disappear once the API comes back.
  // Then merge any new server cards that we don't already have locally.
  const local = await listLocal();
  await boot; // the Cards tab is on the screen before the session has been read
  const { token } = getAuthSnapshot();
  let remote: Card[];
  try {
    remote = await api.listCards();
  } catch {
    return { cards: await listLocal(), source: 'local' }; // some may have left the phone since
  }
  // The sign-in attaches the cards of this phone to the account. Its request may have got lost, or only the answer.
  const owned = (c: Card) => !!c.userId && !local.some(l => l.id === c.id && !l.userId);
  if (token && !remote.every(owned)) await attachCards().catch(() => {});
  // A card without a slug never reached the server, or the answer got lost.
  // In the second case the server has its twin: take that, else send the card.
  const refused: string[] = [];
  for (const { id } of local.filter(c => !c.slug)) {
    const card = await getCard(id); // it may have changed since
    if (!card || card.slug || card.refused) continue;
    const at = remote.findIndex(r => sameDetails(r, card));
    const reason = (await send(card, token, at < 0 ? undefined : remote.splice(at, 1)[0])).refused;
    if (reason && await changeCard(id, now => (now.refused ? undefined : { ...now, refused: reason }))) {
      refused.push(`"${card.name}" is on this phone only. ${reason} Edit the card and save it to send it again.`);
    }
  }
  const localIds = new Set(local.map(c => c.id));
  for (const c of remote) {
    if (localIds.has(c.id) || await getCard(c.id)) continue;
    if (accountDeleted(token)) break; // the list is older than the deletion
    await saveLocal(c);
  }

  const cards = await listLocal();
  // Nobody waits for pictures, an upload may take a minute. What does not go
  // up now stays a file on the card and is tried again the next time.
  for (const c of cards) void sendPictures(c.id);
  return { cards, source: 'remote', notice: (!accountDeleted(token) && refused.join('\n\n')) || undefined };
}

/** The stored card a screen knows by this id. It may have got its server id since. */
export async function findCard(id: string): Promise<Card | undefined> {
  return (await getCard(id)) ?? getCard((await sent.get(id))?.id ?? id);
}

/** Throws, with words for the user, when the server refuses the card: then it
 *  is not kept on this phone either, and the form still has it. */
export async function createCardSynced(input: Card): Promise<Card> {
  // ALWAYS save locally first so the user sees something even if the
  // API is unreachable. Generate a stable id if the input doesn't have
  // one (emptyCard sets id=''). A card the server did not take is sent
  // again when the Cards tab opens.
  const { token } = getAuthSnapshot();
  const card: Card = { ...input, id: input.id || freshId(), createdAt: Date.now(), updatedAt: Date.now() };
  await saveLocal(card);
  const saved = await send(card, token);
  if (saved.refused) {
    await deleteLocal(card.id);
    throw new Error(saved.refused);
  }
  return saved;
}

/** Cards on their way to the server, by the id they had on this phone. */
const sent = new Map<string, Promise<Card>>();

/** Put a card of this phone on the server, or take its twin from there: once,
 *  also when two callers ask. `madeIn` is the session it was made in. Gives the
 *  card back as it was if the server did not answer, and with the reason in
 *  `refused` if it will never take it. */
function send(card: Card, madeIn: string | null, twin?: Card): Promise<Card> {
  let answer = sent.get(card.id);
  if (!answer) {
    answer = (twin ? replaceLocal(card, twin, madeIn) : create(card, madeIn)).catch(e => {
      sent.delete(card.id);
      const never = e instanceof ApiError && e.status >= 400 && e.status < 500 && ![408, 429].includes(e.status);
      return never ? { ...card, refused: e.status === 401 ? refusal(e) : NOT_ACCEPTED } : card;
    });
    sent.set(card.id, answer);
  }
  return answer;
}

/** Nothing of a deleted account goes to the server any more, or back to this phone. */
function stopIfDeleted(madeIn: string | null): void {
  if (accountDeleted(madeIn)) throw new ApiError(401, null, 'the account was deleted');
}

async function create(card: Card, madeIn: string | null): Promise<Card> {
  const body = {
    ...card,
    id: undefined as unknown as string, // the server gives id and slug
    slug: undefined,
    deviceId: await getDeviceId(),
  };
  // 401: the account behind the session is gone and the app has just signed
  // itself out. The card then belongs to this device, like any other, unless the
  // user has asked to delete that account: then the card has left the phone with
  // it, or it waits there until it is saved again (see holdBack).
  const post = async () => {
    stopIfDeleted(madeIn);
    return api.createCard(body);
  };
  const saved = await post().catch(async e => {
    const here = e instanceof ApiError && e.status === 401 ? await getCard(card.id) : undefined;
    if (here && !here.refused) return post();
    throw e;
  });
  return replaceLocal(card, saved, madeIn);
}

/** The server's card takes the place of the one that was made here. Pictures
 *  that are still files stay on it until sendPictures has brought them up. */
async function replaceLocal(made: Card, saved: Card, madeIn: string | null): Promise<Card> {
  const card = { ...((await getCard(saved.id)) ?? saved) }; // a twin may be on this phone already
  for (const [field] of PICTURES) {
    if (!card[field] && made[field]?.startsWith('file:')) card[field] = made[field];
  }
  await deleteLocal(made.id);
  stopIfDeleted(madeIn); // the answer may come after the clean-up
  await saveLocal(card);
  return card;
}

/** The card as the server knows it, for a screen that opened it before it was sent. */
async function current(card: Card): Promise<Card> {
  const saved = card.slug ? undefined : await sent.get(card.id);
  return saved?.slug ? { ...card, id: saved.id, slug: saved.slug } : card;
}

/** Upload the pictures of a card that are still files on this phone, and give
 *  the server their addresses. Nothing else of the card is sent, and only what
 *  the card still has then: the user may have edited it in the meantime. Never
 *  throws; returns a notice as updateCardSynced does. */
export async function sendPictures(id: string): Promise<string | undefined> {
  const cards = await listLocal();
  const card = cards.find(c => c.id === id);
  // Two versions of one card (app/merge.tsx): the pictures of both would go to the same address.
  if (cards.some(c => c.slug && c.slug === card?.slug && c.id !== id)) {
    return PICTURES.some(([field]) => card?.[field]?.startsWith('file:'))
      ? 'Your account has another version of this card. Choose on the Account tab which one to keep: the picture is sent after that.'
      : undefined;
  }
  let failed = false;
  for (const [field, suffix] of PICTURES) {
    const file = card?.[field];
    if (!card?.slug || !file?.startsWith('file:')) continue;
    try {
      const url = await uploadPhoto(card.slug + suffix, file);
      if ((await getCard(id))?.[field] !== file) continue;
      await api.updateCard(id, { [field]: url });
      await changeCard(id, now => (now[field] === file ? { ...now, [field]: url } : undefined));
    } catch { failed = true; }
  }
  return failed
    ? 'The picture could not be uploaded, so others do not see it yet. It is sent again when you open your cards.'
    : undefined;
}

/** Save an edit here and on the server. Throws, with words for the user, when
 *  the server refuses it: then nothing has changed on this phone either.
 *  Returns a notice when the card is saved but others do not see all of it.
 *
 *  `opened` is the card as the form got it. This phone's copy may be older than the
 *  one on the server, so a picture goes along only if the user changed it here: the
 *  server removes the picture it replaces, and that may be a newer one. */
export async function updateCardSynced(edited: Card, opened: Card): Promise<string | undefined> {
  const next = { ...(await current(edited)) };
  // Not on the server yet: it goes there when the Cards tab opens.
  if (!next.slug) {
    const kept = await changeCard(next.id, () => ({ ...next, refused: undefined }));
    if (!kept) throw new Error(refusal(new ApiError(401, null, 'it has left the phone, with its account')));
    return undefined;
  }

  const stored = await getCard(next.id);
  mustBeReadable(); // it says what else has to go along
  const changed: typeof PICTURES[number][0][] = [];
  const files: Partial<Card> = {}; // pictures to upload once the edit is saved
  for (const [field] of PICTURES) {
    const here = edited[field] !== opened[field];
    if (!here && stored) next[field] = stored[field]; // it may have gone up since the form was opened
    if (here || stored?.unsent?.includes(field)) changed.push(field);
    if (next[field]?.startsWith('file:')) files[field] = next[field];
  }
  const { id, deviceId, unsent, ...patch } = next;
  void deviceId; void unsent;
  for (const [field] of PICTURES) if (!changed.includes(field)) delete patch[field];
  try {
    const saved = await api.updateCard(id, patch);
    await changeCard(id, () => ({ ...saved, ...files })); // unless it has left the phone since, with its account
  } catch (e) {
    void postCrash({ where: 'edit-card-patch', error: String(e), cardId: id });
    if (e instanceof ApiError && e.status < 500) throw new Error(refusal(e));
    // A file needs no mark: sendPictures sees that it has not gone up yet.
    const kept = await changeCard(id, () => ({ ...next, unsent: changed.filter(field => !files[field]) }));
    if (!kept) throw new Error(refusal(e));
    return 'The server did not answer, so others still see the old card. Your change is on this phone: save the card again later.';
  }
  return sendPictures(id);
}

/** Delete a card everywhere. Throws, with words for the user, when the server
 *  did not do it: the card is then still public, so it stays on this phone. */
export async function deleteCardSynced(opened: Card): Promise<void> {
  const card = await current(opened);
  await getCard(card.id);
  mustBeReadable(); // or it is deleted on the server only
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

const NOT_ACCEPTED = 'The server did not accept these details.';

export function refusal(e: unknown): string {
  switch (e instanceof ApiError ? e.status : 0) {
    case 401: return 'You have been signed out. Sign in again on the Account tab, then repeat this.';
    case 403: return 'This card belongs to another account or phone. Sign in with the account that owns it, then repeat this.';
    case 404: return 'This card no longer exists on the server.';
    case 400: return NOT_ACCEPTED;
    default: return 'The server did not answer. Check your connection and try again.';
  }
}

export function sameDetails(a: Card, b: Card): boolean {
  const details = (c: Card) => JSON.stringify([
    c.name, c.label || 'Work', c.title || '', c.company || '', c.emails ?? [], c.phones ?? [],
    (c.socials ?? []).map(s => [s.kind, s.url]), c.template || 'mono', c.customColor || '',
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
