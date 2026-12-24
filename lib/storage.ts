// AsyncStorage-backed local card storage. Switched from MMKV-v4-Nitro
// after build 16 silently crashed on the JSI bridge in RN 0.81 new arch.
// AsyncStorage is async (everything returns a Promise) but battle-tested
// and never crashes the native layer.

import AsyncStorage from '@react-native-async-storage/async-storage';
import type { Card } from './types';

const KEY_CARDS = 'cards.v1';
const KEY_DEFAULT = 'cards.defaultId';

/** The list as it is stored. Fails if the phone cannot read it: whoever changes the list must not
 *  take that for an empty one and store it again. What is no list at all is none. */
export async function readList<T>(key: string): Promise<T[]> {
  const raw = await AsyncStorage.getItem(key);
  try {
    const list: unknown = JSON.parse(raw ?? '');
    return Array.isArray(list) ? list as T[] : [];
  } catch {
    return [];
  }
}

const readCards = async () => (await readList<Card>(KEY_CARDS)).map(withoutDeadLogo);

/** The cards to show, or to look something up. To change them: `readCards`, in turn. */
export const listCards = (): Promise<Card[]> => readCards().catch(() => []);

/** The LinkedIn import used to take logos from logo.clearbit.com, which no longer
 *  exists. A card that still has such an address has no logo. The server clears
 *  its own copy: this phone's may be older, and a newer logo would go with it. */
const withoutDeadLogo = (c: Card): Card =>
  (c.brandLogoUrl?.startsWith('https://logo.clearbit.com/') ? { ...c, brandLogoUrl: null } : c);

// Every write reads the whole list and stores it again. They run one after the
// other, or a picture that goes up in the background would undo a Save.
let writes: Promise<unknown> = Promise.resolve();
export function inTurn<T>(write: () => Promise<T>): Promise<T> {
  const done = writes.then(write);
  writes = done.catch(() => {});
  return done;
}

export function saveCard(card: Card): Promise<void> {
  return inTurn(async () => {
    const cards = await readCards();
    const idx = cards.findIndex(c => c.id === card.id);
    card.updatedAt = Date.now();
    if (idx >= 0) cards[idx] = card;
    else cards.push(card);
    await AsyncStorage.setItem(KEY_CARDS, JSON.stringify(cards));
    if (cards.length === 1) await setDefaultId(card.id);
  });
}

/** Change a card as it is stored at this moment. `change` returns undefined to
 *  leave it alone. Tells whether something was changed. */
export function changeCard(id: string, change: (now: Card) => Card | undefined): Promise<boolean> {
  return inTurn(async () => {
    const cards = await readCards();
    const idx = cards.findIndex(c => c.id === id);
    const next = idx < 0 ? undefined : change(cards[idx]);
    if (!next) return false;
    cards[idx] = next;
    await AsyncStorage.setItem(KEY_CARDS, JSON.stringify(cards));
    return true;
  });
}

export function deleteCard(id: string): Promise<void> {
  return inTurn(async () => {
    const cards = (await readCards()).filter(c => c.id !== id);
    await AsyncStorage.setItem(KEY_CARDS, JSON.stringify(cards));
    if ((await getDefaultId()) === id) await setDefaultId(cards[0]?.id);
  });
}

export async function getCard(id: string): Promise<Card | undefined> {
  return (await listCards()).find(c => c.id === id);
}

export async function getDefaultId(): Promise<string | undefined> {
  return (await AsyncStorage.getItem(KEY_DEFAULT)) || undefined;
}

export async function setDefaultId(id: string | undefined): Promise<void> {
  if (id) await AsyncStorage.setItem(KEY_DEFAULT, id);
  else await AsyncStorage.removeItem(KEY_DEFAULT);
}
