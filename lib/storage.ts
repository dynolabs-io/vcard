// AsyncStorage-backed local card storage. Switched from MMKV-v4-Nitro
// after build 16 silently crashed on the JSI bridge in RN 0.81 new arch.
// AsyncStorage is async (everything returns a Promise) but battle-tested
// and never crashes the native layer.

import { disk, mustBeReadable } from './disk';
import type { Card } from './types';

const KEY_CARDS = 'cards.v1';
const KEY_DEFAULT = 'cards.defaultId';

export async function listCards(): Promise<Card[]> {
  try {
    const raw = await disk.getItem(KEY_CARDS);
    if (!raw) return [];
    return (JSON.parse(raw) as Card[]).map(withoutDeadLogo);
  } catch {
    return [];
  }
}

/** The LinkedIn import used to take logos from logo.clearbit.com, which no longer
 *  exists. A card that still has such an address has no logo. The server clears
 *  its own copy: this phone's may be older, and a newer logo would go with it. */
const withoutDeadLogo = (c: Card): Card =>
  (c.brandLogoUrl?.startsWith('https://logo.clearbit.com/') ? { ...c, brandLogoUrl: null } : c);

// Every write reads the whole list and stores it again. They run one after the
// other, or a picture that goes up in the background would undo a Save.
let writes: Promise<unknown> = Promise.resolve();
export function inTurn<T>(write: () => Promise<T>): Promise<T> {
  const done = writes.then(write).then(result => {
    mustBeReadable(); // or "nothing to change" only means that the list could not be read
    return result;
  });
  writes = done.catch(() => {});
  return done;
}

export function saveCard(card: Card): Promise<void> {
  return inTurn(async () => {
    const cards = await listCards();
    const idx = cards.findIndex(c => c.id === card.id);
    card.updatedAt = Date.now();
    if (idx >= 0) cards[idx] = card;
    else cards.push(card);
    await disk.setItem(KEY_CARDS, JSON.stringify(cards));
    if (cards.length === 1) await setDefaultId(card.id);
  });
}

/** Change a card as it is stored at this moment. `change` returns undefined to
 *  leave it alone. Tells whether something was changed. */
export function changeCard(id: string, change: (now: Card) => Card | undefined): Promise<boolean> {
  return inTurn(async () => {
    const cards = await listCards();
    const idx = cards.findIndex(c => c.id === id);
    const next = idx < 0 ? undefined : change(cards[idx]);
    if (!next) return false;
    cards[idx] = next;
    await disk.setItem(KEY_CARDS, JSON.stringify(cards));
    return true;
  });
}

export function deleteCard(id: string): Promise<void> {
  return inTurn(async () => {
    const cards = (await listCards()).filter(c => c.id !== id);
    await disk.setItem(KEY_CARDS, JSON.stringify(cards));
    if ((await getDefaultId()) === id) await setDefaultId(cards[0]?.id);
  });
}

export async function getCard(id: string): Promise<Card | undefined> {
  return (await listCards()).find(c => c.id === id);
}

export async function getDefaultId(): Promise<string | undefined> {
  return (await disk.getItem(KEY_DEFAULT)) || undefined;
}

export async function setDefaultId(id: string | undefined): Promise<void> {
  if (id) await disk.setItem(KEY_DEFAULT, id);
  else await disk.removeItem(KEY_DEFAULT);
}
