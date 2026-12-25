// Rolodex storage — local-first, server-sync when signed in.
//
// Anonymous flow: scans live in AsyncStorage only. Signing in later
// uploads them via POST /v1/scans and they become part of the user's
// account-bound rolodex (synced across devices).
//
// What does not reach the server is sent by the next pushLocalScans: new scans,
// edits and deletions. If only the answer got lost, the server has the scan and this
// phone does not know its id: then it is looked up in the server's list, before
// the scan is sent again or deleted. A scan of something else than a Dynolabs
// card has no targetSlug and never leaves the phone.

import { api, ApiError, type ServerScan } from './api';
import { accountDeleted, getAuthSnapshot } from './auth';
import { disk } from './disk';
import { inTurn } from './storage';
import type { Card } from './types';

const KEY = 'dynolabs.scans.v1';
/** Scans deleted on this phone that the server may still have. */
const DELETED_KEY = 'dynolabs.scans.deleted.v1';
/** The account whose session was refused while its scans were on this phone. */
const LEFT_BY_KEY = 'dynolabs.scans.leftBy';

export type ScanRecord = {
  id: string;             // local UUID; replaced with server id once uploaded
  serverId?: string;      // server id once synced
  account?: string;       // the account it was made in, or that has it on the server
  targetSlug: string;
  /** The card as it was when it was scanned, or when the server was last asked for it. The list shows this one;
   *  the page of the contact asks the server for the latest and needs this only when it gets no answer. */
  cardSnapshot?: {
    name: string;
    title?: string;
    company?: string;
    phones?: string[];
    emails?: string[];
    photoUrl?: string;
    offensive?: boolean;
  };
  notes: string;
  tags: string[];
  lat?: number;
  lon?: number;
  placeName?: string;
  eventName?: string;
  /** Opt-in: when true, owner of the scanned card can see WHO scanned
   *  them in their Inbox. Defaults to false (anonymous). */
  reveal?: boolean;
  scannedAt: string;     // ISO
  createdAt: string;
  updatedAt: string;     // the last edit on this phone; the same as createdAt without one
  /** What the server had when it was last heard: a field that is different now was changed on this
   *  phone. null: the server no longer has the scan. Undefined: nobody knows, see `guess`. */
  known?: (Details & { updatedAt?: string }) | null;
  /** The edit that was sent and not answered: the server may have it. */
  tried?: Details;
};

/** What the user can edit. */
type Details = { notes: string; tags: string[]; placeName?: string; eventName?: string };

function freshId(): string {
  const a = new Uint8Array(16);
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(a);
  } else {
    for (let i = 0; i < a.length; i++) a[i] = Math.floor(Math.random() * 256);
  }
  return Array.from(a, b => b.toString(16).padStart(2, '0')).join('');
}

async function read<T>(key: string): Promise<T[]> {
  try {
    const raw = await disk.getItem(key);
    if (!raw) return [];
    return JSON.parse(raw) as T[];
  } catch {
    return [];
  }
}

const readAll = () => read<ScanRecord>(KEY);

async function writeAll(scans: ScanRecord[]): Promise<void> {
  await disk.setItem(KEY, JSON.stringify(scans));
}

export async function listScans(): Promise<ScanRecord[]> {
  const local = await readAll();
  // Newest first.
  return [...local].sort((a, b) => +new Date(b.scannedAt) - +new Date(a.scannedAt));
}

export async function getScan(id: string): Promise<ScanRecord | null> {
  const all = await readAll();
  return all.find(s => s.id === id) ?? null;
}

export async function createScan(
  input: Omit<ScanRecord, 'id' | 'createdAt' | 'updatedAt'>,
): Promise<ScanRecord> {
  const now = new Date().toISOString();
  const rec: ScanRecord = {
    id: freshId(),
    account: getAuthSnapshot().user?.id,
    createdAt: now,
    updatedAt: now,
    ...input,
  };
  await inTurn(async () => writeAll([...await readAll(), rec]));
  await send(rec.id);
  return (await getScan(rec.id)) ?? rec;
}

/** Change a scan as it is stored at this moment. */
function change(id: string, how: (now: ScanRecord) => ScanRecord): Promise<ScanRecord | null> {
  return inTurn(async () => {
    const all = await readAll();
    const idx = all.findIndex(s => s.id === id);
    if (idx < 0) return null;
    all[idx] = how(all[idx]);
    await writeAll(all);
    return all[idx];
  });
}

/** The name of a card that was scanned without a connection. */
export const OFFLINE_NAME = '(offline scan)';
const nameless = (s: ScanRecord) => !!s.targetSlug && [undefined, '', OFFLINE_NAME].includes(s.cardSnapshot?.name);

const snapshot = ({ name, title, company, phones, emails, photoUrl, offensive }: Card) =>
  ({ name, title, company, phones, emails, photoUrl: photoUrl ?? undefined, offensive });

/** The page of a contact has got its card: from now on the list shows that one too, covered or not. */
export const keepCard = (id: string, card: Card) => change(id, now => ({ ...now, cardSnapshot: snapshot(card) }));

/** A scan that came from the server says only whose card it is, and one made without a connection
 *  not much more. Gets those cards and keeps them, or the list has no names. `show` is called at the
 *  start and after every round, and says whether to go on. */
export async function fetchMissingCards(show: () => Promise<boolean>): Promise<void> {
  const slugs = [...new Set((await readAll()).filter(nameless).map(s => s.targetSlug))];
  let answered = true;
  while (await show() && answered && slugs.length) {
    const cards = new Map<string, Card>();
    await Promise.all(slugs.splice(0, 8).map(slug => api.publicCard(slug).then(
      card => { cards.set(slug, card); },
      e => { answered &&= e instanceof ApiError && e.status === 404; }, // 404: only this card is gone
    )));
    if (!cards.size) continue;
    await inTurn(async () => {
      const all = await readAll();
      if (!all.length) return; // deleted meanwhile, or the phone could not read them
      await writeAll(all.map(s => {
        const card = nameless(s) && cards.get(s.targetSlug);
        return card ? { ...s, cardSnapshot: snapshot(card) } : s;
      }));
    });
  }
}

/** The server leaves out what is empty. */
const details = (s: Partial<Details>): Details =>
  ({ notes: s.notes ?? '', tags: s.tags ?? [], placeName: s.placeName || undefined, eventName: s.eventName || undefined });
const sameDetails = (a: Partial<Details>, b: Partial<Details>) => JSON.stringify(details(a)) === JSON.stringify(details(b));

type Scanned = { targetSlug?: string; scannedAt?: string };
/** Whole seconds: the server writes the fraction its own way, and nobody scans the
 *  same card twice in one second. No time is like no other. */
const second = (time = '') => Date.parse(time.replace(/\.\d+/, ''));
/** The same scan, where only one side knows the server's id. */
const same = (a: Scanned, b: Scanned) => a.targetSlug === b.targetSlug && second(a.scannedAt) === second(b.scannedAt);

/** Never edited on this phone. The version of May 2026 kept the server's own updatedAt with a scan it got
 *  from there: that has microseconds, a time of this phone has three digits after the second. */
const untouched = (s: ScanRecord) => s.updatedAt === s.createdAt || !/\.\d{3}Z$/.test(s.updatedAt);

/** Whether it has an edit that the server may lack. */
const edited = (s: ScanRecord) => !!s.tried || (s.known ? !sameDetails(s, s.known) : s.known === undefined && !untouched(s));

/** Versions before `known` sent an edit once and noted nothing. Their edit counts if nobody has changed
 *  the server's copy, or only earlier. But they sent every field, also what they had not heard of: so no
 *  notes win over notes only by being later, and the tags of both sides stay. */
function guess(s: ScanRecord, remote: ServerScan): Details {
  const here = details(s), there = details(remote);
  if (untouched(s)) return here;
  if (remote.updatedAt === remote.createdAt) return there; // as it was made: what is different was changed here
  const later = second(s.updatedAt) > second(remote.updatedAt);
  const ours = later ? here.notes : !there.notes;
  return { ...here, notes: ours ? there.notes : here.notes, tags: [] };
}

/** Whether the server has said something newer about this scan already. Both times are the server's,
 *  with as many digits after the second as it needs. */
const outdated = (s: ScanRecord, updatedAt = '') => updatedAt.replace('Z', '') < (s.known?.updatedAt ?? '').replace('Z', '');

/** Tags that were changed on both sides since `was`: all changes. */
const bothTags = (here: string[], there: string[], was: string[]) => [
  ...there.filter(t => here.includes(t) || !was.includes(t)),
  ...here.filter(t => !was.includes(t) && !there.includes(t)),
];

/** The scan with the server's copy taken in. A field that was changed on one side only is the changed
 *  one. Notes changed on both sides: the ones from here, unless the others hold them. */
function takeIn(s: ScanRecord, remote: ServerScan): ScanRecord {
  const here = details(s), there = details(remote), { tried } = s, was = { ...(s.known ?? guess(s, remote)) };
  // It may have arrived: then what is there comes from here, or was written by someone who has seen it. A new
  // tag that is not there may also never have arrived: it stays.
  if (tried) {
    // Put back here as they were, and written by someone else there: theirs.
    if (there.notes === tried.notes || (there.notes && there.notes !== was.notes && here.notes !== was.notes)) was.notes = tried.notes;
    was.tags = [...new Set([...was.tags, ...there.tags])]
      .filter(t => (tried.tags.includes(t) === there.tags.includes(t) ? there : was).tags.includes(t));
  }
  const ours = here.notes !== was.notes && (there.notes === was.notes || !there.notes.includes(here.notes));
  return {
    ...s,
    notes: ours ? here.notes : there.notes,
    tags: bothTags(here.tags, there.tags, was.tags),
    placeName: here.placeName === was.placeName ? there.placeName : here.placeName,
    eventName: here.eventName === was.eventName ? there.eventName : here.eventName,
    known: { ...there, updatedAt: remote.updatedAt },
    tried: remote.updatedAt === s.known?.updatedAt ? tried : undefined,
  };
}

/** Scans on their way to the server: two screens may ask for the same one. */
const sending = new Set<string>();
/** What the server has, asked once for all scans of one push. */
let there: Promise<ServerScan[]> | undefined;

/** Put a scan on the server, if somebody is signed in and it is not there yet, or its edits.
 *  `again`: it may have been sent before, and only the answer got lost. */
async function send(id: string, again = false): Promise<boolean> {
  const { signedIn, user, token } = getAuthSnapshot();
  if (!signedIn || sending.has(id)) return false;
  sending.add(id);
  const list = (fresh = !again) => (there = (fresh ? undefined : there) ?? api.scansList());
  try {
    const rec = await getScan(id);
    if (!rec?.targetSlug) return false;
    if (rec.serverId) {
      await sendEdits(id, list);
      return false;
    }
    // Whoever made the scan wanted to be seen, not the next one to sign in here.
    const reveal = rec.account === undefined || rec.account === user?.id ? rec.reveal : false;
    const twin = again ? (await list()).find(r => same(r, rec)) : undefined;
    // If only the answer gets lost, this is what the server has.
    // Unless it is in another account: what that one has is still known.
    const others = !!rec.account && rec.account !== user?.id;
    if (!twin) await change(id, now => ({ ...now, known: (others && now.known) || details(rec) }));
    // Someone else has signed in meanwhile: it would go out under that name.
    if (getAuthSnapshot().token !== token) return false;
    const { id: serverId, updatedAt } = twin ?? await api.scansCreate({
      targetSlug: rec.targetSlug, ...details(rec), lat: rec.lat, lon: rec.lon, reveal, scannedAt: rec.scannedAt,
    });
    const kept = await inTurn(async () => {
      const all = (await readAll()).filter(s => s.serverId !== serverId); // pullServerScans may have been faster
      const now = all.find(s => s.id === id);
      if (now) {
        const next = { ...now, serverId, account: user?.id, reveal };
        const there = twin ? takeIn(next, twin) : { ...next, known: { ...details(rec), updatedAt } };
        await writeAll(all.map(s => (s === now ? there : s)));
      } else if (!accountDeleted(token)) await queueDeletion({ id, serverId, account: user?.id }); // deleted while it was on its way
      return !!now;
    });
    if (kept) await sendEdits(id, list);
    else await sendDeletions();
    return kept;
  } catch {
    there = undefined; // this one may have arrived
    return false; // offline ok
  } finally {
    sending.delete(id);
  }
}

/** Give the server the edits of a scan it has. It replaces every field, so what another phone has changed
 *  there comes here first. Only `send` calls this: one request at a time for each scan, or an earlier edit
 *  could arrive after a later one. */
async function sendEdits(id: string, list: (fresh?: boolean) => Promise<ServerScan[]>): Promise<void> {
  for (let refused = 0; refused < 5;) {
    const { signedIn, user, token } = getAuthSnapshot();
    const rec = await getScan(id);
    if (!signedIn || !rec?.serverId || !edited(rec)) return;
    if (rec.account && rec.account !== user?.id) return; // only that account can do it
    const { serverId } = rec;
    // Not in the list: it may be older than the scan, so the next request decides.
    const theirs = (await list(refused > 0 || undefined)).find(r => r.id === serverId);
    // After a refusal the new list counts, whatever the times say.
    const old = (now: ScanRecord) => !refused && outdated(now, theirs?.updatedAt);
    const mine = await change(id, now => {
      const next = !theirs || now.serverId !== serverId || old(now) ? now : takeIn(now, theirs);
      return edited(next) ? { ...next, tried: details(next) } : next;
    });
    if (mine?.serverId !== serverId || !mine.tried || getAuthSnapshot().token !== token) return;
    const heard = await api.scansUpdate(serverId, details(mine), mine.known?.updatedAt).then(
      ({ updatedAt }) => ({ known: { ...details(mine), updatedAt } }),
      e => {
        if (!(e instanceof ApiError) || e.status >= 500) throw e; // it may have arrived: `tried` stays
        // 404: deleted on another phone. That stands, a new scan could show the user's name again. The
        // text stays here, and is sent only if a list from the server has the scan after all.
        if (e.status === 404) return { known: null };
        // 412: another phone was faster. Once more, with what it has changed. Anything else: not now.
        refused += e.status === 412 ? 1 : 5;
        return {};
      },
    );
    await change(id, now => (now.serverId === serverId ? { ...now, ...heard, tried: undefined } : now));
  }
}

/** `opened` is the scan as the screen got it: what the user has not changed there may be newer here by now. */
export async function updateScan(id: string, patch: Partial<ScanRecord>, opened?: ScanRecord): Promise<ScanRecord | null> {
  const next = await change(id, now => {
    const mine = { ...now, ...patch, id };
    if (opened && patch.notes === opened.notes) mine.notes = now.notes;
    if (opened && patch.tags) mine.tags = bothTags(patch.tags, now.tags, opened.tags);
    if (sameDetails(mine, now)) return mine;
    // Never edited in an older version either: then this is what the server had.
    const known = now.known === undefined && now.serverId && untouched(now) ? details(now) : now.known;
    return { ...mine, known, updatedAt: new Date().toISOString() };
  });
  if (next?.serverId) await send(id);
  return next;
}

export async function deleteScan(id: string): Promise<void> {
  await inTurn(async () => {
    const all = await readAll();
    const rec = all.find(s => s.id === id);
    const account = rec?.account ?? getAuthSnapshot().user?.id; // records of older versions do not say it
    if (rec?.serverId) await queueDeletion({ id, serverId: rec.serverId, account });
    // It is on its way, or it arrived and the answer got lost.
    else if (rec?.targetSlug && account !== undefined) {
      await queueDeletion({ id, account, targetSlug: rec.targetSlug, scannedAt: rec.scannedAt });
    }
    await writeAll(all.filter(s => s.id !== id));
  });
  await sendDeletions();
}

/** `id` is the one on this phone. Without a serverId the scan is found by its card and time. */
type Deletion = Scanned & { id?: string; serverId?: string; account?: string };

/** Deleted since the app was started: a list from the server that was on its way
 *  at that moment must not bring them back. */
const deletedNow = new Set<string>();

/** Only inside inTurn, like every change of what is stored. */
async function queueDeletion(d: Deletion): Promise<void> {
  if (d.serverId) deletedNow.add(d.serverId);
  const others = (await read<Deletion>(DELETED_KEY)).filter(o => !o.id || o.id !== d.id);
  await disk.setItem(DELETED_KEY, JSON.stringify([...others, d]));
}

/** Look up the server ids that waiting deletions lack. A scan that is not in the
 *  server's list never arrived; one that is on its way now is left for later. */
async function findDeleted(): Promise<void> {
  const { signedIn, user, token } = getAuthSnapshot();
  const open = (await read<Deletion>(DELETED_KEY))
    .filter(d => !d.serverId && !sending.has(d.id ?? '') && (!d.account || d.account === user?.id));
  if (!signedIn || open.length === 0) return;
  const found = (await api.scansList()).filter(r => open.some(d => same(d, r)));
  await inTurn(async () => {
    if (accountDeleted(token)) return; // and the server has erased them all
    const left = (await read<Deletion>(DELETED_KEY)).filter(d => d.serverId || !open.some(o => o.id === d.id));
    for (const { id } of found) deletedNow.add(id);
    await disk.setItem(DELETED_KEY,
      JSON.stringify([...left, ...found.map(r => ({ serverId: r.id, account: user?.id }))]));
  });
}

/** Delete on the server what was deleted here. It may hold the name the user had
 *  revealed, so this is repeated until the server has answered. */
async function sendDeletions(): Promise<void> {
  await findDeleted().catch(() => {}); // no list: they wait
  for (const { serverId, account } of await read<Deletion>(DELETED_KEY)) {
    const { signedIn, user } = getAuthSnapshot();
    if (!signedIn) return;
    if (!serverId || (account && account !== user?.id)) continue; // only that account can do it
    deletedNow.add(serverId);
    try {
      await api.scansDelete(serverId);
    } catch (e) {
      if (!(e instanceof ApiError)) return; // no connection
      if (e.status !== 404) continue;
    }
    await inTurn(async () => {
      const left = (await read<Deletion>(DELETED_KEY)).filter(d => d.serverId !== serverId);
      await disk.setItem(DELETED_KEY, JSON.stringify(left));
    });
  }
}

/** Forget every scanned contact on this phone (account deletion). */
export async function clearScans(): Promise<void> {
  const me = getAuthSnapshot().user?.id;
  await inTurn(async () => {
    await disk.removeItem(KEY);
    // The server has erased the scans of this account. Another one still has its own.
    const left = (await read<Deletion>(DELETED_KEY)).filter(d => d.account && d.account !== me);
    await disk.setItem(DELETED_KEY, JSON.stringify(left));
  });
}

/** The session of this account was refused; its scans stay on the phone. */
export async function scansLeftBy(userId: string): Promise<void> {
  await disk.setItem(LEFT_BY_KEY, userId);
}

/** This account signs out. A scan that does not say whose it is (made before anybody
 *  signed in, or by an older version) is from now on this account's. */
export async function scansBelongTo(userId: string): Promise<void> {
  await inTurn(async () => writeAll((await readAll()).map(s => ({ ...s, account: s.account ?? userId }))));
}

/** Someone has signed in after that. In another account the server ids of the
 *  old one mean nothing: without them the scans are sent like new ones. The same
 *  account (its session had only expired) has them already and keeps the ids. */
async function takeOverScans(): Promise<void> {
  const leftBy = await disk.getItem(LEFT_BY_KEY);
  if (leftBy === null) return;
  if (leftBy !== getAuthSnapshot().user?.id) {
    await inTurn(async () => writeAll((await readAll()).map(s => ({
      ...s, serverId: undefined, tried: undefined, known: s.known && edited(s) ? s.known : undefined,
    }))));
  }
  await disk.removeItem(LEFT_BY_KEY);
}

/** Merge the user's server scans into local store (run after sign-in). A scan that is
 *  here already gets what was changed on another phone, see `takeIn`. */
export async function pullServerScans(): Promise<{ added: number }> {
  const { signedIn, user, token } = getAuthSnapshot();
  if (!signedIn) return { added: 0 };
  await takeOverScans(); // first, or the ids of this account's own scans would go too
  try {
    const remote = await api.scansList();
    return await inTurn(async () => {
      if (accountDeleted(token)) return { added: 0 }; // the list is older than the deletion
      const local = await readAll();
      const stored = JSON.stringify(local);
      const here = [...local, ...await read<Deletion>(DELETED_KEY)];
      const known = new Set(here.map(s => s.serverId));
      const unsure = here.filter(s => !s.serverId); // sent or deleted by the next push
      let added = 0;
      for (const r of remote) {
        const at = local.findIndex(s => s.serverId === r.id);
        if (at >= 0) local[at] = { ...(outdated(local[at], r.updatedAt) ? local[at] : takeIn(local[at], r)), account: user?.id };
        if (known.has(r.id) || deletedNow.has(r.id) || unsure.some(s => same(s, r))) continue;
        local.push({
          id: freshId(),
          serverId: r.id,
          account: user?.id,
          targetSlug: r.targetSlug,
          notes: r.notes ?? '',
          tags: r.tags ?? [],
          lat: r.lat,
          lon: r.lon,
          placeName: r.placeName,
          eventName: r.eventName,
          scannedAt: r.scannedAt,
          createdAt: r.createdAt,
          updatedAt: r.createdAt,
          known: { ...details(r), updatedAt: r.updatedAt },
        });
        added++;
      }
      if (JSON.stringify(local) !== stored) await writeAll(local);
      return { added };
    });
  } catch {
    return { added: 0 };
  }
}

/** Push what the server has not heard of: scans without a serverId, edits and deletions. */
export async function pushLocalScans(): Promise<{ pushed: number }> {
  const { signedIn, token } = getAuthSnapshot();
  if (!signedIn) return { pushed: 0 };
  await takeOverScans();
  there = undefined;
  let pushed = 0;
  for (const s of await readAll()) {
    if (getAuthSnapshot().token !== token) break; // the list is not this account's
    if ((!s.serverId || edited(s)) && await send(s.id, true)) pushed++;
  }
  await sendDeletions();
  return { pushed };
}

/** The tags with one more, unless it is empty or there already. */
export function withTag(tags: string[], typed: string): string[] {
  const tag = typed.trim();
  return !tag || tags.includes(tag) ? tags : [...tags, tag];
}

/** Helper: collect tags ever used across all scans for picker reuse. */
export async function knownTags(): Promise<string[]> {
  const all = await readAll();
  const set = new Set<string>();
  for (const s of all) for (const t of s.tags) set.add(t);
  return [...set].sort();
}
