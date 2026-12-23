// Tests of the app's own code against a made-up server: what the edit and
// account screens do, and what goes over the wire. No device, no network, no
// extra package. Run after `npm ci`:
//
//     node --test scripts/test_app.cjs
//
// The native modules and React's hooks are replaced by the small stand-ins
// below; lib/, components/CardForm and the screens are the real files.
/* global __dirname, __filename */

const assert = require('node:assert/strict');
const fs = require('node:fs');
const Module = require('node:module');
const path = require('node:path');
const { test } = require('node:test');
const ts = require('typescript');

const ROOT = path.resolve(__dirname, '..');
const API = 'https://api.test', CDN = 'https://cdn.test';
const NATIVE_ID = '3f2b8c1e-0d4a-4b6f-9c55-7a1e2d3c4b5a';

const compile = (m, file) => m._compile(ts.transpileModule(fs.readFileSync(file, 'utf8'), {
  compilerOptions: { module: 'commonjs', target: 'es2022', esModuleInterop: true, jsx: 'react-jsx' },
}).outputText, file);
Module._extensions['.ts'] = Module._extensions['.tsx'] = compile;

// Components are only names here: <View> becomes { type: 'View', props }.
const named = extra => new Proxy(extra, { get: (o, k) => (k in o ? o[k] : k) });
const element = (type, props) => ({ type, props });

let env;   // the phone and the server of the running test
let frame; // the hooks of the component being rendered

const hook = init => {
  const { state } = frame, i = frame.next++;
  if (!(i in state)) state[i] = init();
  return [state[i], v => { state[i] = typeof v === 'function' ? v(state[i]) : v; }];
};
const stubs = {
  react: {
    useState: init => hook(() => (typeof init === 'function' ? init() : init)),
    useRef: init => hook(() => ({ current: init }))[0],
    useEffect: fn => { hook(() => { queueMicrotask(fn); }); },
    useCallback: fn => fn,
  },
  'react/jsx-runtime': { jsx: element, jsxs: element, Fragment: 'Fragment' },
  'react-native': named({
    Alert: { alert: (title, text, buttons) => { env.alerts.push({ title, text, buttons }); } },
    Keyboard: { dismiss() {} },
    Platform: { OS: 'ios' },
    StyleSheet: { create: s => s, hairlineWidth: 1 },
    useColorScheme: () => 'light',
    useWindowDimensions: () => ({ width: 390, height: 844 }),
  }),
  'react-native-safe-area-context': named({}),
  'expo-linking': named({}),
  'expo-symbols': named({}),
  'expo-router': {
    useLocalSearchParams: () => env.params,
    useRouter: () => ({ back: () => { env.left = true; }, dismissAll() {} }),
    useFocusEffect: fn => { hook(() => { queueMicrotask(fn); }); },
  },
  'expo-constants': { __esModule: true, default: { expoConfig: { extra: { apiBase: API, cdnBase: CDN, webBase: 'https://web.test' } } } },
  'expo-modules-core': { uuid: { v4: () => NATIVE_ID } },
  'expo-apple-authentication': {
    isAvailableAsync: async () => true, signInAsync: async () => ({ identityToken: 'apple' }), AppleAuthenticationScope: {},
  },
  'expo-web-browser': {},
  'expo-secure-store': {
    getItemAsync: async k => env.keychain.get(k) ?? null,
    setItemAsync: async (k, v) => { env.keychain.set(k, v); },
    deleteItemAsync: async k => { env.keychain.delete(k); },
  },
  '@react-native-async-storage/async-storage': { __esModule: true, default: {
    getItem: async k => env.storage.get(k) ?? null,
    setItem: async (k, v) => { env.storage.set(k, v); },
    removeItem: async k => { env.storage.delete(k); },
  } },
  'expo-file-system': { Paths: { cache: 'cache' }, File: class { constructor(dir, name) { this.uri = `file:///${dir}/${name}`; } create() {} write() {} } },
  'expo-sharing': { shareAsync: async () => {} },
  '@/components/CropScreen': named({}),
  '@/components/CardView': named({}),
};
const load = Module._load;
Module._load = function (request, ...rest) {
  if (request in stubs) return stubs[request];
  return load.call(this, request.startsWith('@/') ? path.join(ROOT, request.slice(2)) : request, ...rest);
};

/** The app is started again: nothing is left but what the phone has stored. */
function restart() {
  for (const f of Object.keys(require.cache)) {
    if (f.startsWith(ROOT) && !f.includes('node_modules') && f !== __filename) delete require.cache[f];
  }
}

/** A phone with these cards, a server that answers through `server`. */
async function phone({ cards = [], scans = [], signedIn = false, deviceId = 'dev-1', server = () => ({}) } = {}) {
  restart();
  env = { alerts: [], calls: [], params: {}, left: false, logged: '', storage: new Map(), keychain: new Map() };
  if (deviceId) env.storage.set('device.id', deviceId);
  env.storage.set('cards.v1', JSON.stringify(cards));
  env.storage.set('dynolabs.scans.v1', JSON.stringify(scans));
  if (signedIn) {
    env.keychain.set('dynolabs.session.token', 'tok');
    env.keychain.set('dynolabs.session.user', '{"id":"u1","name":"Ada"}');
  }
  globalThis.fetch = async (url, init = {}) => {
    url = String(url);
    if (url.startsWith('file:')) return new Response('jpeg');
    if (url.endsWith('/v1/crash')) { env.logged += init.body; return new Response(null, { status: 204 }); }
    const call = { method: init.method ?? 'GET', url, headers: init.headers ?? {}, signal: init.signal };
    if (typeof init.body === 'string') call.body = JSON.parse(init.body);
    env.calls.push(call);
    const { status = 200, body } = await server(call);
    return new Response(status === 204 ? null : JSON.stringify(body ?? { error: 'x' }), { status });
  };
  const lib = n => require(path.join(ROOT, 'lib', n));
  await lib('auth').bootAuth();
  return {
    lib,
    cards: () => JSON.parse(env.storage.get('cards.v1')),
    calls: method => env.calls.filter(c => c.method === method),
    signedIn: () => lib('auth').getAuthSnapshot().signedIn,
  };
}

const settle = () => new Promise(r => { setImmediate(r); });
/** Long enough for everything that does not wait for a server. */
const quiet = async () => { for (let i = 0; i < 20; i++) await settle(); };
const nodes = n => (Array.isArray(n) ? n.flatMap(nodes) : n?.props ? [n, ...nodes(n.props.children)] : []);
const text = n => (Array.isArray(n) ? n.map(text).join('') : n?.props ? text(n.props.children) : typeof n === 'string' ? n : '');
const mount = Component => {
  const own = { state: [] };
  return () => { frame = own; own.next = 0; return Component(); };
};
const button = (tree, label) => {
  const b = nodes(tree).filter(n => n.type === 'Pressable' && text(n) === label).pop();
  assert.ok(b, `no button "${label}" on the screen`);
  return b.props;
};
const answer = async label => { await env.alerts.at(-1).buttons.find(b => b.text === label).onPress(); };

/** Opens the edit screen of a card the way the router does. */
async function edit(id) {
  env.params = { id };
  const screen = mount(require(path.join(ROOT, 'app/card/edit/[id].tsx')).default);
  screen();
  await settle();
  return mount(() => { const own = frame; const el = screen(); frame = own; return el.type(el.props); });
}
async function rename(form, from, to) {
  nodes(form()).find(n => n.type === 'TextInput' && n.props.value === from).props.onChangeText(to);
  await button(form(), 'Save changes').onPress();
}

const CARD = {
  id: 'c1', slug: 'abc', label: 'Work', name: 'Ada', emails: [], phones: [], socials: [], template: 'mono',
  userId: 'u1', photoUrl: `${CDN}/p/abc?v=1`, brandLogoUrl: `${CDN}/p/abc-brand?v=1`, createdAt: 1, updatedAt: 1,
};
const patched = c => ({ body: { ...CARD, ...c.body } });
const refuses = status => () => ({ status });
const unreachable = () => { throw new TypeError('Network request failed'); };

// ── Deleting a card ──────────────────────────────────────────────────

for (const [why, server] of [['403', refuses(403)], ['401', refuses(401)], ['500', refuses(500)], ['no connection', unreachable]]) {
  test(`delete, ${why}: the card stays and the user is told`, async () => {
    const p = await phone({ cards: [CARD], server });
    button((await edit('c1'))(), 'Delete card').onPress();
    await answer('Delete');
    assert.equal(p.cards().length, 1);
    assert.equal(env.left, false);
    assert.equal(env.alerts.at(-1).title, 'Could not delete card');
  });
}

for (const [why, status] of [['done', 204], ['already gone', 404]]) {
  test(`delete, ${why}: the card leaves the phone`, async () => {
    const p = await phone({ cards: [CARD], server: refuses(status) });
    button((await edit('c1'))(), 'Delete card').onPress();
    await answer('Delete');
    assert.equal(p.cards().length, 0);
    assert.equal(env.left, true);
  });
}

test('delete waits 20 seconds for the server', async t => {
  const p = await phone({ cards: [CARD], server: c => new Promise((_, reject) => {
    c.signal.addEventListener('abort', () => reject(Object.assign(new Error('x'), { name: 'AbortError' })));
  }) });
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const { api } = p.lib('api');
  let over = false;
  const done = api.deleteCard('c1').catch(() => { over = true; });
  await settle();
  t.mock.timers.tick(19_900);
  await settle();
  assert.equal(over, false);
  t.mock.timers.tick(200);
  await done;
  assert.equal(over, true);
});

test('delete of a card that never reached the server asks nobody', async () => {
  const p = await phone({ cards: [{ ...CARD, slug: undefined }], server: unreachable });
  button((await edit('c1'))(), 'Delete card').onPress();
  await answer('Delete');
  assert.equal(p.cards().length, 0);
});

// ── Editing a card ───────────────────────────────────────────────────

for (const status of [400, 401, 403, 404]) {
  test(`edit, ${status}: nothing changes and the user is told`, async () => {
    const p = await phone({ cards: [CARD], server: refuses(status) });
    await rename(await edit('c1'), 'Ada', 'Eve');
    assert.equal(p.cards()[0].name, 'Ada');
    assert.equal(env.left, false);
    assert.equal(env.alerts.at(-1).title, 'Could not save card');
  });
}

test('edit without a connection: kept on the phone, and the user is told', async () => {
  const p = await phone({ cards: [CARD], server: unreachable });
  await rename(await edit('c1'), 'Ada', 'Eve');
  assert.equal(p.cards()[0].name, 'Eve');
  assert.equal(env.alerts.length, 1);
});

test('edit that works: saved, no message', async () => {
  const p = await phone({ cards: [CARD], server: patched });
  await rename(await edit('c1'), 'Ada', 'Eve');
  assert.equal(p.cards()[0].name, 'Eve');
  assert.equal(env.left, true);
  assert.deepEqual(env.alerts, []);
});

// ── Pictures ─────────────────────────────────────────────────────────

for (const [open, remove, field] of [['Change photo', 'Remove photo', 'photoUrl'], [null, 'Remove logo', 'brandLogoUrl']]) {
  test(`${remove}: goes to the server as null`, async () => {
    await phone({ cards: [CARD], server: patched });
    const form = await edit('c1');
    if (open) button(form(), open).onPress();
    else nodes(form()).find(n => n.type === 'Pressable' && nodes(n).some(k => k.props.source?.uri === CARD.brandLogoUrl)).props.onPress();
    await answer(remove);
    await button(form(), 'Save changes').onPress();
    const { body } = env.calls.find(c => c.method === 'PATCH');
    assert.equal(body[field], null);
    assert.ok(field in body);
  });
}

test('failed upload: no file: address leaves the phone, the rest is saved, the user is told', async () => {
  const mine = { ...CARD, photoUrl: 'file:///p.jpg', brandLogoUrl: 'file:///l.jpg' };
  const p = await phone({ cards: [mine], server: c => (c.method === 'POST' ? { status: 502 } : patched(c)) });
  await rename(await edit('c1'), 'Ada', 'Eve');
  const [patch] = p.calls('PATCH');
  assert.equal(patch.body.name, 'Eve');
  assert.ok(!('photoUrl' in patch.body) && !('brandLogoUrl' in patch.body));
  assert.equal(p.cards()[0].name, 'Eve');
  assert.match(env.alerts.at(-1)?.text ?? '', /picture/);
});

test('merge: the version of this phone is sent without its file: addresses and its times', async () => {
  const p = await phone({ signedIn: true, server: () => ({ body: { userCards: [] } }) });
  await p.lib('auth').applyMergeResolutions([{ slug: 'abc', winner: 'local', local: { ...CARD, photoUrl: 'file:///p.jpg' } }]);
  assert.match(JSON.stringify(env.calls.map(c => c.body)), /"name":"Ada"/);
  assert.doesNotMatch(JSON.stringify(env.calls.map(c => c.body)), /file:|createdAt|updatedAt/);
});

test('new card: the picture is uploaded, a failure is told, the card exists once', async () => {
  const p = await phone({ server: c => (c.url.startsWith(CDN) ? { status: 502 }
    : c.method === 'POST' ? { status: 201, body: { ...CARD, ...c.body, photoUrl: undefined, brandLogoUrl: undefined } } : patched(c)) });
  const el = mount(require(path.join(ROOT, 'app/card/new.tsx')).default)();
  await el.props.onSubmit({ ...el.props.initial, name: 'Ada', photoUrl: 'file:///p.jpg' });
  assert.doesNotMatch(JSON.stringify(env.calls.map(c => c.body ?? null)), /file:/);
  assert.equal(p.cards().length, 1);
  assert.match(env.alerts.at(-1)?.text ?? '', /picture/);
});

// ── A card made without a connection ─────────────────────────────────

const DRAFT = { ...CARD, id: '', slug: undefined, userId: undefined, photoUrl: undefined, brandLogoUrl: undefined };
/** A server with a memory. `lost` = it stores the first card, the answer never arrives. */
const memory = ({ lost = false } = {}) => {
  const cards = [];
  return { cards, server: c => {
    if (c.url.startsWith(CDN)) return { status: 201, body: { url: `${CDN}/p/s1` } };
    if (c.method === 'GET') return { body: cards };
    if (c.method === 'PATCH') { Object.assign(cards[0], c.body); return { body: cards[0] }; }
    cards.push({ ...c.body, id: `r${cards.length + 1}`, slug: `s${cards.length + 1}` });
    if (lost) { lost = false; throw new TypeError('Network request failed'); }
    return { status: 201, body: cards.at(-1) };
  } };
};

test('card made offline: sent once when the Cards tab opens, with its picture', async () => {
  const { cards, server } = memory();
  let online = false;
  const p = await phone({ server: c => (online ? server(c) : unreachable()) });
  const sync = p.lib('sync');
  await sync.createCardSynced({ ...DRAFT, photoUrl: 'file:///p.jpg' });
  assert.equal(p.cards()[0].slug, undefined);
  online = true;
  await Promise.all([sync.listCardsRemoteOrLocal(), sync.listCardsRemoteOrLocal()]);
  await sync.listCardsRemoteOrLocal();
  await quiet();
  assert.equal(cards.length, 1);
  assert.deepEqual(p.cards().map(c => [c.id, c.slug, c.photoUrl.split('?')[0]]), [['r1', 's1', `${CDN}/p/s1`]]);
});

test('the answer to a new card got lost: the card is not made twice', async () => {
  const { cards, server } = memory({ lost: true });
  const p = await phone({ server });
  await p.lib('sync').createCardSynced(DRAFT);
  assert.equal(p.cards()[0].slug, undefined);
  await p.lib('sync').listCardsRemoteOrLocal();
  assert.equal(cards.length, 1);
  assert.deepEqual(p.cards().map(c => c.id), ['r1']);
});

test('a card that is sent while its edit screen is open: the edit reaches the server', async () => {
  const { cards, server } = memory();
  let online = false;
  const p = await phone({ server: c => (online ? server(c) : unreachable()) });
  const { id } = await p.lib('sync').createCardSynced(DRAFT);
  const form = await edit(id);
  online = true;
  await p.lib('sync').listCardsRemoteOrLocal();
  await rename(form, 'Ada', 'Eve');
  assert.deepEqual(cards.map(c => c.name), ['Eve']);
  assert.deepEqual(p.cards().map(c => [c.id, c.name]), [['r1', 'Eve']]);
});

test('the unsent copy and its twin are both on the phone: no second card, the picture is kept', async () => {
  const { cards, server } = memory();
  const twin = { ...DRAFT, id: 'r1', slug: 's1' };
  cards.push({ ...twin });
  const p = await phone({ cards: [{ ...DRAFT, id: 'local-1', photoUrl: 'file:///p.jpg' }, twin], server });
  await p.lib('sync').listCardsRemoteOrLocal();
  await quiet();
  assert.equal(cards.length, 1);
  assert.deepEqual(p.cards().map(c => [c.id, c.photoUrl.split('?')[0]]), [['r1', `${CDN}/p/s1`]]);
});

test('a card that differs in its look only is no twin', async () => {
  const { cards, server } = memory();
  const other = { ...DRAFT, id: 'r1', slug: 's1' };
  cards.push({ ...other });
  const p = await phone({ cards: [{ ...DRAFT, id: 'local-1', template: 'glass' }, other], server });
  await p.lib('sync').listCardsRemoteOrLocal();
  assert.deepEqual(cards.map(c => c.template), ['mono', 'glass']);
});

test('the first request after an app start waits for the stored session', async () => {
  const p = await phone({ signedIn: true, server: () => ({ body: [] }) });
  restart();
  const list = p.lib('sync').listCardsRemoteOrLocal(); // the Cards tab is there before the root layout has booted
  await quiet();
  await p.lib('auth').bootAuth();
  await list;
  assert.deepEqual(env.calls.map(c => c.headers.Authorization), ['Bearer tok']);
});

/** A card made offline with a photo, then a connection: storage answers once `open` is called. */
async function uploading() {
  const { cards, server } = memory();
  let online = false, open;
  const gate = new Promise(r => { open = r; });
  const p = await phone({ server: async c => {
    if (!online) unreachable();
    if (c.url.startsWith(CDN)) await gate;
    return server(c);
  } });
  const { id } = await p.lib('sync').createCardSynced({ ...DRAFT, photoUrl: 'file:///p.jpg' });
  online = true;
  return { p, cards, id, open: async () => { open(); await quiet(); } };
}

test('the list of cards does not wait for a picture; it goes up afterwards, alone', async () => {
  const { p, cards, open } = await uploading();
  const { cards: shown } = await p.lib('sync').listCardsRemoteOrLocal();
  assert.deepEqual(shown.map(c => [c.slug, c.photoUrl]), [['s1', 'file:///p.jpg']]);
  await open();
  assert.deepEqual(p.calls('PATCH').map(c => Object.keys(c.body)), [['photoUrl']]);
  assert.equal(cards[0].photoUrl, p.cards()[0].photoUrl);
  assert.match(cards[0].photoUrl, /^https:/);
});

test('a picture that did not go up is tried again when the Cards tab opens', async () => {
  let down = true;
  const { cards, server } = memory();
  const p = await phone({ server: c => (down && c.url.startsWith(CDN) ? { status: 502 } : server(c)) });
  await p.lib('sync').createCardSynced({ ...DRAFT, photoUrl: 'file:///p.jpg' });
  await p.lib('sync').listCardsRemoteOrLocal();
  await quiet();
  assert.equal(p.cards()[0].photoUrl, 'file:///p.jpg');
  down = false;
  restart();
  await p.lib('auth').bootAuth();
  await p.lib('sync').listCardsRemoteOrLocal();
  await quiet();
  assert.match(cards[0].photoUrl, /^https:/);
});

test('Edit opens a card that got its server id in the meantime', async () => {
  const { p, cards, id, open } = await uploading();
  const list = p.lib('sync').listCardsRemoteOrLocal();
  await quiet();
  const form = await edit(id);
  await open();
  await list;
  await rename(form, 'Ada', 'Eve');
  assert.deepEqual(cards.map(c => c.name), ['Eve']);
});

test('photo removed and card renamed while the photo goes up: both stand', async () => {
  const { p, cards, id, open } = await uploading();
  const form = await edit(id);
  await p.lib('sync').listCardsRemoteOrLocal();
  button(form(), 'Change photo').onPress();
  await answer('Remove photo');
  await rename(form, 'Ada', 'Eve');
  await open();
  assert.deepEqual(cards.map(c => [c.name, c.photoUrl]), [['Eve', null]]);
  assert.deepEqual(p.cards().map(c => [c.name, c.photoUrl]), [['Eve', null]]);
});

test('an older picture never lands on top of a newer one', async () => {
  const open = [];
  const p = await phone({ server: () => new Promise(r => { open.push(() => r({ body: { url: `${CDN}/p/s1` } })); }) });
  const { uploadPhoto } = p.lib('photo');
  const all = [uploadPhoto('s1', 'file:///old.jpg'), uploadPhoto('s1', 'file:///old.jpg'), uploadPhoto('s1', 'file:///new.jpg')];
  await quiet();
  assert.equal(open.length, 1);
  open[0]();
  await quiet();
  assert.equal(open.length, 2);
  open[1]();
  await Promise.all(all);
});

test('new card refused with 400: told in the form, not kept, not sent again', async () => {
  const p = await phone({ server: c => (c.method === 'GET' ? { body: [] } : { status: 400 }) });
  const form = mount(() => { const el = require(path.join(ROOT, 'app/card/new.tsx')).default(); return el.type(el.props); });
  await assert.doesNotReject(async () => {
    nodes(form()).find(n => n.type === 'TextInput' && n.props.placeholder === 'Your name').props.onChangeText('Ada');
    await button(form(), 'Save card').onPress();
  });
  assert.equal(env.alerts.at(-1)?.title, 'Could not save card');
  assert.match(env.alerts.at(-1).text, /did not accept/);
  assert.equal(env.left, false);
  await p.lib('sync').listCardsRemoteOrLocal();
  assert.equal(p.calls('POST').length, 1);
  assert.equal(p.cards().length, 0);
});

test('offline card refused later: told once, kept, sent again only after an edit', async () => {
  const { cards, server } = memory();
  let online = false;
  const p = await phone({ server: c => (!online ? unreachable() : c.method === 'POST' && c.body.name === 'Ada' ? { status: 400 } : server(c)) });
  const { id } = await p.lib('sync').createCardSynced(DRAFT);
  online = true;
  const open = async () => { mount(require(path.join(ROOT, 'app/(tabs)/index.tsx')).default)(); await quiet(); };
  await open();
  await open();
  assert.equal(p.calls('POST').length, 2); // one without a connection, one refused
  assert.equal(env.alerts.length, 1);
  assert.match(env.alerts[0].text, /Ada.*did not accept/s);
  assert.equal(p.cards().length, 1);
  await rename(await edit(id), 'Ada', 'Eve');
  await open();
  assert.deepEqual(cards.map(c => c.name), ['Eve']);
  assert.equal(p.cards()[0].slug, 's1');
  assert.equal(p.cards()[0].refused, undefined);
});

for (const status of [408, 429, 500]) {
  test(`new card, ${status}: kept and sent again later`, async () => {
    const { cards, server } = memory();
    let busy = true;
    const p = await phone({ server: c => (busy && c.method === 'POST' ? { status } : server(c)) });
    await p.lib('sync').createCardSynced(DRAFT);
    busy = false;
    await p.lib('sync').listCardsRemoteOrLocal();
    assert.equal(cards.length, 1);
  });
}

// ── What the server log gets ─────────────────────────────────────────

test('sharing a card writes no contact details into the log', async () => {
  const p = await phone();
  await p.lib('share').shareVCard({ ...DRAFT, name: 'Ada Lovelace', company: 'Engines', emails: ['ada@example.com'], phones: ['+15550100'] });
  assert.match(env.logged, /share-vcard/);
  assert.doesNotMatch(env.logged, /Ada|Engines|example\.com|5550100/);
});

// ── Session and account ──────────────────────────────────────────────

test('401 for a session signs the app out and keeps the cards', async () => {
  const p = await phone({ signedIn: true, cards: [CARD], server: refuses(401) });
  assert.equal(p.signedIn(), true);
  await p.lib('api').api.scansList().catch(() => {});
  assert.equal(p.signedIn(), false);
  assert.equal(env.keychain.size, 0);
  assert.equal(p.cards().length, 1);
});

test('401 without a session, and 403 with one, sign nobody out', async () => {
  let p = await phone({ signedIn: true, server: refuses(403) });
  await p.lib('api').api.scansList().catch(() => {});
  assert.equal(p.signedIn(), true);
  p = await phone({ server: refuses(401) });
  await assert.rejects(p.lib('api').api.linkedInSignIn('bad'));
});

test('new card in the session of a deleted account: signed out, the card belongs to the phone', async () => {
  const p = await phone({ signedIn: true, server: c => (c.headers.Authorization ? { status: 401 }
    : { status: 201, body: { ...CARD, ...c.body, userId: undefined } }) });
  const card = await p.lib('sync').createCardSynced({ ...CARD, id: 'x' });
  assert.equal(p.signedIn(), false);
  assert.equal(card.slug, 'abc');
  assert.equal(p.cards().length, 1);
});

test('delete account: also removes the scanned contacts, and the dialog says so', async () => {
  const unsent = { ...DRAFT, id: 'local-1' };
  const p = await phone({ signedIn: true, cards: [CARD, unsent], scans: [{ id: 's1', serverId: 'r1', cardSnapshot: { name: 'Third Party' }, tags: [] }],
    server: refuses(204) });
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
  screen();
  await settle();
  button(screen(), 'Delete account').onPress();
  assert.match(env.alerts[0].text, /contacts you scanned/);
  assert.doesNotMatch(env.alerts[0].text, /Wallet passes stop working/);
  await answer('Delete account');
  assert.deepEqual(await p.lib('scans').listScans(), []);
  assert.equal(p.cards().length, 0);
  assert.equal(p.signedIn(), false);
});

/** Account deleted, or not (`gone`), while the answer got lost. Any session is refused afterwards if it is gone. */
async function lostDeletion({ gone }) {
  const state = { gone, sent: false };
  const p = await phone({ signedIn: true, cards: [CARD], scans: [SCAN], server: c => {
    if (c.method === 'DELETE' && !state.sent) { state.sent = true; throw new TypeError('Network request failed'); }
    return state.gone ? { status: 401 } : { body: { id: 'u1' } };
  } });
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
  const press = async () => {
    screen();
    await settle();
    button(screen(), 'Delete account').onPress();
    await answer('Delete account');
  };
  await press();
  assert.equal(p.signedIn(), true);
  assert.equal(env.alerts.at(-1).title, 'Account not deleted');
  return { p, press, state };
}
const SCAN = { id: 's1', serverId: 'r1', targetSlug: 'other', cardSnapshot: { name: 'Third Party' }, tags: [] };
const erased = async p => {
  assert.deepEqual(await p.lib('scans').listScans(), []);
  assert.equal(p.cards().length, 0);
  assert.equal(p.signedIn(), false);
  assert.equal(env.keychain.size, 0);
  assert.equal(env.alerts.at(-1).title, 'Account deleted');
};

test('delete account, answer lost: the second try finishes on the phone and says so', async () => {
  const { p, press } = await lostDeletion({ gone: true });
  await press();
  await erased(p);
});

test('delete account, answer lost, app started again: finishes by itself and says so once', async () => {
  const { p } = await lostDeletion({ gone: true });
  const before = env.alerts.length;
  restart();
  await p.lib('auth').bootAuth();
  p.lib('api').api.scansList().catch(() => {});
  await quiet();
  await erased(p);
  assert.equal(env.alerts.length, before + 1);
});

test('delete account, answer lost: a card that was never sent is not published afterwards', async () => {
  const { p } = await lostDeletion({ gone: true });
  await p.lib('storage').saveCard({ ...DRAFT, id: 'local-1' });
  env.calls = [];
  const real = globalThis.fetch;
  // As the real server: the list falls back to the device, a new card is refused, without a session it is made.
  globalThis.fetch = (url, init = {}) => {
    const call = `${init.method ?? 'GET'} ${init.headers?.Authorization ? 'session' : 'phone'}`;
    if (call === 'GET session') return Promise.resolve(new Response('[]'));
    if (call === 'POST phone' && !String(url).endsWith('/v1/crash')) { env.calls.push({ method: 'POST', published: true }); return Promise.resolve(new Response('{}', { status: 201 })); }
    return real(url, init);
  };
  const { notice } = await p.lib('sync').listCardsRemoteOrLocal();
  await erased(p);
  assert.equal(notice, undefined);
  assert.ok(!env.calls.some(c => c.published));
});

test('delete account, the request got lost: the account is still there, a much later 401 erases nothing', async () => {
  const { p, state } = await lostDeletion({ gone: false });
  restart();
  await p.lib('auth').bootAuth();
  await quiet();
  state.gone = true; // the session has expired
  await p.lib('api').api.scansList().catch(() => {});
  assert.equal(p.signedIn(), false);
  assert.equal(p.cards().length, 1);
  assert.equal((await p.lib('scans').listScans()).length, 1);
});

test('delete account, first try answered with 401: not taken for a deletion', async () => {
  const p = await phone({ signedIn: true, cards: [CARD], scans: [SCAN], server: refuses(401) });
  await assert.rejects(p.lib('auth').deleteAccount());
  assert.equal(p.signedIn(), false);
  assert.equal(p.cards().length, 1);
  assert.equal((await p.lib('scans').listScans()).length, 1);
});

for (const [who, id, sent] of [['another account', 'u2', 1], ['the same account', 'u1', 0]]) {
  test(`scans kept after a 401, then ${who} signs in: sent ${sent} times`, async () => {
    const p = await phone({ signedIn: true, scans: [SCAN], server: c => {
      if (c.headers.Authorization === 'Bearer tok') return { status: 401 };
      if (c.url.endsWith('/v1/auth/apple')) return { body: { token: 'tok2', user: { id } } };
      if (c.url.endsWith('/v1/scans')) return c.method === 'POST' ? { status: 201, body: { id: 'r9' } } : { body: [] };
      return { body: {} };
    } });
    await p.lib('api').api.scansInbox().catch(() => {});
    assert.equal(p.signedIn(), false);
    await p.lib('auth').signInWithApple();
    await p.lib('scans').pushLocalScans();
    const posts = p.calls('POST').filter(c => c.url.endsWith('/v1/scans'));
    assert.deepEqual(posts.map(c => c.body.targetSlug), sent ? ['other'] : []);
    assert.equal((await p.lib('scans').listScans())[0].serverId, sent ? 'r9' : 'r1');
  });
}

// ── Device id ────────────────────────────────────────────────────────

test('a new device id comes from the native random source', async () => {
  const p = await phone({ deviceId: null });
  assert.equal(await p.lib('device').getDeviceId(), NATIVE_ID);
  assert.equal(env.storage.get('device.id'), NATIVE_ID);
});

test('an existing device id stays, and travels in the header only', async () => {
  const p = await phone({ deviceId: 'dev-1', server: () => ({ body: [] }) });
  await p.lib('sync').listCardsRemoteOrLocal();
  assert.equal(env.calls[0].headers['X-Device-Id'], 'dev-1');
  assert.equal(env.calls[0].url, `${API}/v1/cards`);
});
