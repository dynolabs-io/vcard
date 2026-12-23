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
  },
  'react/jsx-runtime': { jsx: element, jsxs: element, Fragment: 'Fragment' },
  'react-native': named({
    Alert: { alert: (title, text, buttons) => { env.alerts.push({ title, text, buttons }); } },
    Keyboard: { dismiss() {} },
    Platform: { OS: 'ios' },
    StyleSheet: { create: s => s, hairlineWidth: 1 },
    useColorScheme: () => 'light',
  }),
  'react-native-safe-area-context': named({}),
  'expo-linking': named({}),
  'expo-symbols': named({}),
  'expo-router': {
    useLocalSearchParams: () => env.params,
    useRouter: () => ({ back: () => { env.left = true; }, dismissAll() {} }),
  },
  'expo-constants': { __esModule: true, default: { expoConfig: { extra: { apiBase: API, cdnBase: CDN, webBase: 'https://web.test' } } } },
  'expo-modules-core': { uuid: { v4: () => NATIVE_ID } },
  'expo-apple-authentication': { isAvailableAsync: async () => true },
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
};
const load = Module._load;
Module._load = function (request, ...rest) {
  if (request in stubs) return stubs[request];
  return load.call(this, request.startsWith('@/') ? path.join(ROOT, request.slice(2)) : request, ...rest);
};

/** A phone with these cards, a server that answers through `server`. */
async function phone({ cards = [], scans = [], signedIn = false, deviceId = 'dev-1', server = () => ({}) } = {}) {
  for (const f of Object.keys(require.cache)) {
    if (f.startsWith(ROOT) && !f.includes('node_modules') && f !== __filename) delete require.cache[f];
  }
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
