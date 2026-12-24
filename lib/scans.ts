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

import AsyncStorage from '@react-native-async-storage/async-storage';
import { api, ApiError, type ServerScan } from './api';
import { accountDeleted, getAuthSnapshot } from './auth';
import { inTurn } from './storage';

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
  /** Snapshot of the card at scan time. We DON'T use this to display
   *  in the rolodex — we always fetch the latest from the server. This
   *  is only the offline fallback when the card is unreachable. */
  cardSnapshot?: {
    name: string;
    title?: string;
    company?: string;
    phones?: string[];
    emails?: string[];
    photoUrl?: string;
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
  /** Whether it has an edit that the server has not confirmed. Undefined: nobody knows, see `ahead`. */
  unsent?: boolean;
};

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
    const raw = await AsyncStorage.getItem(key);
    if (!raw) return [];
    return JSON.parse(raw) as T[];
  } catch {
    return [];
  }
}

const readAll = () => read<ScanRecord>(KEY);

async function writeAll(scans: ScanRecord[]): Promise<void> {
  await AsyncStorage.setItem(KEY, JSON.stringify(scans));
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

/** What the user can edit. The server leaves out what is empty. */
const details = (s: ScanRecord | ServerScan) =>
  ({ notes: s.notes ?? '', tags: s.tags ?? [], placeName: s.placeName || undefined, eventName: s.eventName || undefined });
const sameDetails = (a: ScanRecord | ServerScan, b: ScanRecord | ServerScan) =>
  JSON.stringify(details(a)) === JSON.stringify(details(b));

type Scanned = { targetSlug?: string; scannedAt?: string };
/** Whole seconds: the server writes the fraction its own way, and nobody scans the
 *  same card twice in one second. No time is like no other. */
const second = (time = '') => Date.parse(time.replace(/\.\d+/, ''));
/** The same scan, where only one side knows the server's id. */
const same = (a: Scanned, b: Scanned) => a.targetSlug === b.targetSlug && second(a.scannedAt) === second(b.scannedAt);

/** Whether this phone has an edit that the server's copy lacks. Versions before the mark `unsent` tried
 *  once and noted nothing: their edit counts if nobody has changed the server's copy, or only earlier. */
function ahead(s: ScanRecord, remote: ServerScan): boolean {
  if (s.unsent !== undefined) return s.unsent;
  return s.updatedAt !== s.createdAt && !sameDetails(s, remote)
    && (remote.updatedAt === remote.createdAt || second(s.updatedAt) > second(remote.updatedAt));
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
  try {
    const rec = await getScan(id);
    if (!rec?.targetSlug) return false;
    if (rec.serverId) {
      await sendEdits(id);
      return false;
    }
    // Whoever made the scan wanted to be seen, not the next one to sign in here.
    const reveal = rec.account === undefined || rec.account === user?.id ? rec.reveal : false;
    const twin = again ? (await (there ??= api.scansList())).find(r => same(r, rec)) : undefined;
    const theirs = twin && !ahead(rec, twin) ? twin : undefined; // perhaps edited on another phone since
    if (twin && !theirs) await api.scansUpdate(twin.id, details(rec));
    const { id: serverId } = twin ?? await api.scansCreate({
      targetSlug: rec.targetSlug, ...details(rec), lat: rec.lat, lon: rec.lon, reveal, scannedAt: rec.scannedAt,
    });
    const kept = await inTurn(async () => {
      const all = (await readAll()).filter(s => s.serverId !== serverId); // pullServerScans may have been faster
      const now = all.find(s => s.id === id);
      if (now) {
        const unsent = !sameDetails(now, rec); // edited while it was on its way
        const next = { ...now, ...(theirs && !unsent && details(theirs)), serverId, account: user?.id, reveal, unsent };
        await writeAll(all.map(s => (s === now ? next : s)));
      } else if (!accountDeleted(token)) await queueDeletion({ id, serverId, account: user?.id }); // deleted while it was on its way
      return !!now;
    });
    if (kept) await sendEdits(id);
    else await sendDeletions();
    return kept;
  } catch {
    there = undefined; // this one may have arrived
    return false; // offline ok
  } finally {
    sending.delete(id);
  }
}

/** Give the server the edits of a scan it has. Only `send` calls this: one request at a
 *  time for each scan, or an earlier edit could arrive after a later one. */
async function sendEdits(id: string): Promise<void> {
  for (;;) {
    const { signedIn, user } = getAuthSnapshot();
    const rec = await getScan(id);
    if (!signedIn || !rec?.serverId || !rec.unsent) return;
    if (rec.account && rec.account !== user?.id) return; // only that account can do it
    // 404: deleted on another phone. That stands, a new scan could show the user's name again. The
    // text stays here, and is sent only if a list from the server has the scan after all (see `ahead`).
    const done = await api.scansUpdate(rec.serverId, details(rec)).then(() => false, e => {
      if (e instanceof ApiError && e.status === 404) return undefined;
      throw e;
    });
    await change(id, now => ({ ...now, unsent: sameDetails(now, rec) ? done : true }));
  }
}

export async function updateScan(id: string, patch: Partial<ScanRecord>): Promise<ScanRecord | null> {
  const next = await change(id, now => {
    const mine = { ...now, ...patch, id };
    return sameDetails(mine, now) ? mine : { ...mine, unsent: true, updatedAt: new Date().toISOString() };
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
  await AsyncStorage.setItem(DELETED_KEY, JSON.stringify([...others, d]));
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
    await AsyncStorage.setItem(DELETED_KEY,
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
      await AsyncStorage.setItem(DELETED_KEY, JSON.stringify(left));
    });
  }
}

/** Forget every scanned contact on this phone (account deletion). */
export async function clearScans(): Promise<void> {
  const me = getAuthSnapshot().user?.id;
  await inTurn(async () => {
    await AsyncStorage.removeItem(KEY);
    // The server has erased the scans of this account. Another one still has its own.
    const left = (await read<Deletion>(DELETED_KEY)).filter(d => d.account && d.account !== me);
    await AsyncStorage.setItem(DELETED_KEY, JSON.stringify(left));
  });
}

/** The session of this account was refused; its scans stay on the phone. */
export async function scansLeftBy(userId: string): Promise<void> {
  await AsyncStorage.setItem(LEFT_BY_KEY, userId);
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
  const leftBy = await AsyncStorage.getItem(LEFT_BY_KEY);
  if (leftBy === null) return;
  if (leftBy !== getAuthSnapshot().user?.id) {
    await inTurn(async () => writeAll((await readAll()).map(s => ({ ...s, serverId: undefined, unsent: s.unsent || undefined }))));
  }
  await AsyncStorage.removeItem(LEFT_BY_KEY);
}

/** Merge the user's server scans into local store (run after sign-in). A scan that is
 *  here already takes the server's notes, tags and places, unless it is `ahead`. */
export async function pullServerScans(): Promise<{ added: number }> {
  const { signedIn, user, token } = getAuthSnapshot();
  if (!signedIn) return { added: 0 };
  await takeOverScans(); // first, or the ids of this account's own scans would go too
  try {
    const before = new Map((await readAll()).map(s => [s.id, JSON.stringify(s)]));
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
        const mine = local[at];
        // Changed here since the list was asked for: the list may be older than that, the next one is not.
        if (mine && before.get(mine.id) === JSON.stringify(mine)) {
          local[at] = { ...mine, account: user?.id, ...(ahead(mine, r) ? { unsent: true } : { ...details(r), unsent: false }) };
        }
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
  if (!getAuthSnapshot().signedIn) return { pushed: 0 };
  await takeOverScans();
  there = undefined;
  let pushed = 0;
  for (const { id, serverId, unsent } of await readAll()) {
    if ((!serverId || unsent) && await send(id, true)) pushed++;
  }
  await sendDeletions();
  return { pushed };
}

/** Helper: collect tags ever used across all scans for picker reuse. */
export async function knownTags(): Promise<string[]> {
  const all = await readAll();
  const set = new Set<string>();
  for (const s of all) for (const t of s.tags) set.add(t);
  return [...set].sort();
}
