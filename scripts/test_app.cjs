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
const { execFileSync } = require('node:child_process');
const { createHash } = require('node:crypto');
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
/** iOS asks the user: `answer` is what they tap, undefined if they were asked before and said no. */
const permission = (what, answer) => ({
  get: async () => ({ granted: false, status: 'undetermined', canAskAgain: env[answer] !== undefined }),
  request: async () => { env.asked.push(what); return { granted: env[answer], status: env[answer] ? 'granted' : 'denied' }; },
});
/** The phone takes its time to read and write, if the test says so (`env.slow`, in ms). */
const slowly = o => Object.fromEntries(Object.entries(o).map(([k, f]) => [k, async (...a) => {
  if (env.slow) await new Promise(r => { setTimeout(r, env.slow); });
  if (env.steps !== undefined && env.steps-- <= 0) await new Promise(() => {}); // the app has been ended
  return f(...a);
}]));
/** Any write makes it last what iOS has forgotten; what stands under `written` is new and can be read. */
const forget = written => {
  for (const k of env.forgotten) env.storage.delete(k);
  env.forgotten.clear();
  env.unreadable = env.unreadable?.filter(k => k !== written);
};
const place = permission('place', 'mayLocate'), calendar = permission('calendar', 'mayRead');
/** An event in the calendar of the phone, `from` and `to` in minutes from now. */
const event = (title, from, to, calendarId = 'own') => {
  const [startDate, endDate] = [from, to].map(m => new Date(Date.now() + m * 60_000).toISOString());
  return { title, startDate, endDate, calendarId, allDay: false };
};
const wholeDay = (title, calendarId) => ({ ...event(title, -600, 800, calendarId), allDay: true });
const stubs = {
  react: {
    useState: init => hook(() => (typeof init === 'function' ? init() : init)),
    useRef: init => hook(() => ({ current: init }))[0],
    useEffect: fn => { hook(() => { queueMicrotask(fn); }); },
    useCallback: fn => fn,
    useMemo: fn => fn(),
    Component: class { setState() {} },
  },
  'react/jsx-runtime': { jsx: element, jsxs: element, Fragment: 'Fragment' },
  'react-native': named({
    Alert: {
      alert: (title, text, buttons) => { env.alerts.push({ title, text, buttons }); },
      prompt: (title, text, buttons) => { buttons.at(-1).onPress(env.typed); },
    },
    AppState: { addEventListener: (_, fn) => { env.app.add(fn); return { remove: () => env.app.delete(fn) }; } },
    Keyboard: { dismiss() {} },
    Platform: { OS: 'ios', select: o => o.ios },
    StyleSheet: { create: s => s, hairlineWidth: 1 },
    useColorScheme: () => env.scheme ?? 'light',
    useWindowDimensions: () => ({ width: 390, height: 844 }),
  }),
  'react-native-safe-area-context': named({}),
  'expo-linking': named({ openSettings: async () => { env.settings = true; } }),
  'expo-symbols': named({}),
  'expo-router': {
    useLocalSearchParams: () => env.params,
    useRouter: () => ({ back: () => { env.left = true; }, dismissAll() {}, replace: to => { env.went = to; }, push: to => { env.pushed = to; } }),
    useFocusEffect: fn => { hook(() => { queueMicrotask(() => { env.blur = fn(); }); }); },
    Stack: { Screen: 'Screen' },
  },
  'expo-camera': {
    CameraView: 'CameraView',
    // `env.camera` is what iOS says. The screen hears of a change only if it asks.
    useCameraPermissions: () => {
      const [known, set] = hook(() => env.camera ?? { granted: true });
      const get = async () => { set(env.camera); };
      return [known, async () => { env.asked.push('camera'); await get(); }, get];
    },
  },
  'expo-location': {
    Accuracy: {}, getForegroundPermissionsAsync: place.get, requestForegroundPermissionsAsync: place.request,
    getCurrentPositionAsync: async () => ({ coords: { latitude: 1, longitude: 2 } }), reverseGeocodeAsync: async () => [{ city: 'London' }],
  },
  'expo-calendar': {
    EntityTypes: {}, CalendarType: { SUBSCRIBED: 'subscribed', BIRTHDAYS: 'birthdays' }, getCalendarPermissionsAsync: calendar.get, requestCalendarPermissionsAsync: calendar.request,
    getCalendarsAsync: async () => [
      { id: 'own', type: 'caldav', allowsModifications: true }, { id: 'holidays', type: 'subscribed', allowsModifications: false },
      { id: 'holidays of the account', type: 'caldav', allowsModifications: false }, { id: 'birthdays', type: 'birthdays', allowsModifications: false },
    ],
    // As iOS: all of these calendars that touch the time asked for, the earliest start first.
    getEventsAsync: async (ids, from, to) => (env.events ?? [event('Fair', -60, 60)])
      .filter(e => ids.includes(e.calendarId) && new Date(e.startDate) < to && new Date(e.endDate) > from)
      .sort((a, b) => a.startDate.localeCompare(b.startDate)),
  },
  'expo-contacts': {
    Fields: {}, ContactTypes: { Person: 'person' },
    getPermissionsAsync: async () => ({ status: 'granted' }),
    getContactsAsync: async () => ({ data: env.contacts }),
    getContactByIdAsync: async id => env.contacts.find(c => c.id === id),
    addContactAsync: async c => { env.contacts.push({ id: 'new', ...c }); return 'new'; },
    // As iOS: a field that is not named stays, a list is replaced as a whole.
    updateContactAsync: async c => { env.contactWrites.push(c); Object.assign(env.contacts.find(x => x.id === c.id), c); },
  },
  'expo-image-picker': {
    MediaTypeOptions: {}, requestMediaLibraryPermissionsAsync: async () => { env.asked.push('photos'); return {}; },
    launchImageLibraryAsync: async () => ({ assets: [{ uri: 'file:///picked.jpg' }] }),
  },
  'expo-image-manipulator': { SaveFormat: {}, manipulateAsync: async () => ({ uri: 'file:///cropped.jpg', width: 9, height: 9 }) },
  'react-native-qrcode-svg': { __esModule: true, default: 'QRCode' },
  'expo-constants': { __esModule: true, default: { platform: { ios: { buildNumber: '77' } }, expoConfig: { version: '1.2.3', extra: { apiBase: API, cdnBase: CDN, webBase: 'https://web.test' } } } },
  'expo-modules-core': { uuid: { v4: () => NATIVE_ID } },
  'expo-apple-authentication': {
    isAvailableAsync: async () => true, signInAsync: async () => ({ identityToken: 'apple' }), AppleAuthenticationScope: {},
    AppleAuthenticationButton: 'AppleButton', AppleAuthenticationButtonType: { SIGN_IN: 0 }, AppleAuthenticationButtonStyle: { WHITE: 0, BLACK: 2 },
  },
  'expo-web-browser': { openAuthSessionAsync: async () => ({ type: 'success', url: 'dynolabs-vcard://oauth/linkedin?code=ab' }) },
  'expo-secure-store': slowly({
    getItemAsync: k => env.keychain.get(k) ?? null,
    setItemAsync: (k, v) => { env.keychain.set(k, v); },
    deleteItemAsync: k => { if (env.stuck !== k) env.keychain.delete(k); }, // as iOS: it does not say if it could not
  }),
  '@react-native-async-storage/async-storage': { __esModule: true, default: slowly({
    // As iOS: a key that cannot be read fails once and is then forgotten; the next write of any key makes that last.
    getItem: k => {
      if (env.forgotten.has(k)) return null;
      if (env.unreadable?.includes(k)) { env.forgotten.add(k); throw new Error('unreadable'); }
      return env.storage.get(k) ?? null;
    },
    setItem: (k, v) => { if (env.full) throw new Error('no space left'); forget(k); env.storage.set(k, v); },
    removeItem: k => { forget(k); env.storage.delete(k); },
  }) },
  'expo-file-system': { Paths: { cache: 'cache' }, File: class { constructor(dir, name) { this.uri = `file:///${dir}/${name}`; } create() {} write() {} } },
  'expo-sharing': { shareAsync: async uri => {
    // As iOS: once the address, once the name as Files shows it, without the ending.
    if (env.shareFails) throw new Error(`The file "${uri}" could not be opened. “${path.parse(uri).name}” is damaged`);
  } },
  'react-native-view-shot': { captureRef: async () => 'cG5n' },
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
  env?.forgotten.clear();
}

/** A phone with these cards, a server that answers through `server`. */
async function phone({ cards = [], scans = [], signedIn = false /* or the session */, deviceId = 'dev-1', server = () => ({}) } = {}) {
  restart();
  env = {
    alerts: [], calls: [], params: {}, left: false, logged: '', storage: new Map(), keychain: new Map(),
    app: new Set(), asked: [], contacts: [], contactWrites: [], forgotten: new Set(),
  };
  if (deviceId) env.storage.set('device.id', deviceId);
  env.storage.set('cards.v1', JSON.stringify(cards));
  env.storage.set('dynolabs.scans.v1', JSON.stringify(scans));
  if (signedIn) {
    env.keychain.set('dynolabs.session.token', signedIn === true ? 'tok' : signedIn);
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
/** Waits for something the test expects, 5 s at most. */
const comes = async (what, there) => {
  for (const end = Date.now() + 5000; !there(); await settle()) assert.ok(Date.now() < end, `never came: ${what}`);
};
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
/** Apple draws this button and writes on it. */
const appleButton = tree => nodes(tree).find(n => n.type === 'AppleButton')?.props;
const signInButton = (tree, how) => (how === 'Apple' ? appleButton(tree) : button(tree, `Continue with ${how}`));
const answer = async label => { await env.alerts.at(-1).buttons.find(b => b.text === label).onPress(); };

/** The card on the Cards tab of a large iPhone. */
const cardView = (card, onSend) => mount(() => require(path.join(ROOT, 'components/CardView.tsx'))
  .CardView({ card, qrMode: 'online', onQrModeChange() {}, pageWidth: 440, pageHeight: 746, onSend }))();

/** Opens the edit screen of a card the way the router does. */
async function edit(id) {
  env.params = { id };
  const screen = mount(require(path.join(ROOT, 'app/card/edit/[id].tsx')).default);
  screen();
  await settle();
  return mount(() => { const own = frame; const el = screen(); frame = own; return el.type(el.props); });
}
const input = (form, value) => nodes(form()).find(n => n.type === 'TextInput' && n.props.value === value)?.props;
async function rename(form, from, to) {
  input(form, from).onChangeText(to);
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

for (const [why, server] of [['without a connection', unreachable], ['answered with 503', refuses(503)]]) {
  test(`edit ${why}: kept on the phone, and the user is told to save it again`, async () => {
    const p = await phone({ cards: [CARD], server });
    await rename(await edit('c1'), 'Ada', 'Eve');
    assert.equal(p.cards()[0].name, 'Eve');
    assert.equal(env.alerts.length, 1);
    assert.match(env.alerts[0].text, /save the card again/);
  });
}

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

test('a new picture goes up with Save, not when it is chosen: Cancel changes nothing for others', async () => {
  const p = await phone({ cards: [CARD], server: c => (c.method === 'POST' ? { status: 201, body: { url: `${CDN}/p/abc` } } : patched(c)) });
  const form = await edit('c1');
  button(form(), 'Change photo').onPress();
  await answer('Choose from library');
  await nodes(form()).find(n => n.type === 'CropScreen').props.onDone({});
  assert.deepEqual(p.calls('POST'), []);
  await button(form(), 'Save changes').onPress();
  assert.deepEqual(p.calls('POST').map(c => c.url), [`${CDN}/p/abc`]);
  assert.match(p.cards()[0].photoUrl, /^https:.*v=/);
});

const DEAD = 'https://logo.clearbit.com/engines.example';

test('a logo address at the service that no longer exists: no picture on the screen, gone with the next Save', async () => {
  const p = await phone({ cards: [{ ...CARD, brandLogoUrl: DEAD }], server: patched });
  const [card] = await p.lib('storage').listCards();
  assert.doesNotMatch(JSON.stringify(nodes(cardView(card)).map(n => n.props.source ?? '')), /clearbit/);
  const form = await edit('c1');
  assert.doesNotMatch(JSON.stringify(nodes(form()).map(n => n.props.source ?? '')), /clearbit/);
});

const PICTURES = ['photoUrl', 'brandLogoUrl'];
const sent = call => Object.fromEntries(PICTURES.filter(f => f in call.body).map(f => [f, call.body[f]]));

for (const [what, old] of [
  ['the pictures of the LinkedIn import', { photoUrl: 'https://media.example/ada.jpg', brandLogoUrl: DEAD }],
  ['no pictures', { photoUrl: null, brandLogoUrl: undefined }],
]) {
  test(`this phone has an older copy with ${what}: an edit of the name sends no picture and brings the newer ones here`, async () => {
    const p = await phone({ cards: [{ ...CARD, ...old }], server: patched });
    await rename(await edit('c1'), 'Ada', 'Eve');
    assert.deepEqual(p.calls('PATCH').map(sent), [{}]);
    assert.deepEqual(p.cards().map(c => [c.name, c.photoUrl, c.brandLogoUrl]), [['Eve', CARD.photoUrl, CARD.brandLogoUrl]]);
  });
}

test('the card gets a newer photo while its form is open: Save does not send the old one', async () => {
  const p = await phone({ cards: [{ ...CARD, photoUrl: 'https://media.example/ada.jpg' }], server: unreachable });
  const form = await edit('c1');
  await p.lib('storage').saveCard(CARD); // as a sign-in does
  await rename(form, 'Ada', 'Eve');
  assert.deepEqual(p.calls('PATCH').map(sent), [{}]);
  assert.equal(p.cards()[0].photoUrl, CARD.photoUrl);
});

for (const [open, remove, field] of [['Change photo', 'Remove photo', 'photoUrl'], [null, 'Remove logo', 'brandLogoUrl']]) {
  test(`${remove} without a connection: goes out with the next Save, once, and nothing else of the pictures`, async () => {
    let online = false;
    const p = await phone({ signedIn: true, cards: [CARD], server: c => (online ? patched(c) : unreachable()) });
    let form = await edit('c1');
    if (open) button(form(), open).onPress();
    else nodes(form()).find(n => n.type === 'Pressable' && nodes(n).some(k => k.props.source?.uri === CARD.brandLogoUrl)).props.onPress();
    await answer(remove);
    await button(form(), 'Save changes').onPress();
    restart();
    await p.lib('auth').bootAuth();
    await rename(await edit('c1'), 'Ada', 'Eve'); // still no connection
    online = true;
    await rename(await edit('c1'), 'Eve', 'Eva');
    form = await edit('c1');
    await rename(form, 'Eva', 'Ada');
    assert.deepEqual(p.calls('PATCH').map(sent), [{ [field]: null }, { [field]: null }, { [field]: null }, {}]);
    assert.ok(p.calls('PATCH').every(c => !('unsent' in c.body)));
  });
}

test('photo removed without a connection, then a new one chosen: the new one goes up, and no later edit sends it again', async () => {
  let online = false;
  const p = await phone({ signedIn: true, cards: [CARD], server: c => (!online ? unreachable() : c.method === 'POST' ? { status: 201, body: { url: `${CDN}/p/abc` } }
    : c.method === 'GET' ? { body: [CARD] } : patched(c)) });
  for (const choose of [() => answer('Remove photo'), async form => {
    await answer('Choose from library');
    await nodes(form()).find(n => n.type === 'CropScreen').props.onDone({});
  }]) {
    const form = await edit('c1');
    nodes(form()).filter(n => n.type === 'Pressable' && /^(Change|Add) photo$/.test(text(n))).pop().props.onPress();
    await choose(form);
    await button(form(), 'Save changes').onPress();
  }
  online = true;
  env.calls = [];
  await openTab('index');
  assert.match(p.cards()[0].photoUrl, /^https:/);
  await rename(await edit('c1'), 'Ada', 'Eve');
  assert.deepEqual(p.calls('PATCH').map(c => Object.keys(sent(c))), [['photoUrl'], []]);
});

/** A server where u1 signs in, with Apple or LinkedIn. `state.card` is what it has of CARD. */
const accountServer = state => c => {
  if (!state.online) unreachable();
  if (c.url.startsWith(CDN)) return { status: 201, body: { url: c.url } };
  if (c.url.includes('/oauth/linkedin/authorize')) return { body: { url: 'https://linkedin.test' } };
  if (c.url.includes('/oauth/linkedin/result')) return { body: { sub: '1', name: 'Ada', assertion: 'signed' } };
  if (/\/v1\/auth\/(apple|linkedin)$/.test(c.url)) return { body: { token: 'tok2', user: { id: 'u1' } } };
  if (c.url.endsWith('/v1/cards/claim')) return { body: { claimed: [], userCards: [state.card] } };
  if (c.method === 'PATCH') return { body: Object.assign(state.card, c.body) };
  return { body: [] };
};
/** An account with these cards. As vcard-api it answers 200 also if it could not do what was chosen
 *  (`busy`), and makes a new card each time it is asked for "both", without the pictures of the old
 *  link. `way`: what comes instead of an answer. `lose`: it does it, the answer never arrives. */
function accountCards(...cards) {
  const s = { cards: cards.map(c => ({ ...c })), way: undefined, busy: undefined, lose: false };
  s.server = c => {
    const other = s.way?.(c);
    if (other) return other;
    if (c.url.startsWith(CDN)) return { status: 201, body: { url: `${CDN}${new URL(c.url).pathname}?v=9` } };
    if (c.url.endsWith('/v1/cards') && c.method === 'GET') return { body: s.cards };
    if (c.method === 'PATCH') return { body: Object.assign(s.cards.find(x => c.url.endsWith(`/${x.id}`)), c.body) };
    if (!c.url.endsWith('/v1/cards/claim')) return accountServer({ online: true })(c);
    const resolved = [];
    for (const { slug, winner, local } of c.body.conflicts) {
      const card = s.cards.find(x => x.slug === slug), n = s.cards.length;
      if (s.busy || !card) continue;
      if (winner === 'local') Object.assign(card, local, { id: card.id, slug, userId: 'u1' });
      if (winner === 'both') {
        const old = url => (url?.startsWith(`${CDN}/p/${slug}`) ? undefined : url);
        s.cards.push({ ...local, id: `n${n}`, slug: `new${n}`, userId: 'u1', photoUrl: old(local.photoUrl), brandLogoUrl: old(local.brandLogoUrl) });
      }
      resolved.push(winner === 'both' ? s.cards[n] : card);
    }
    if (s.lose) unreachable();
    return { body: { claimed: [], resolved, userCards: s.cards } };
  };
  return s;
}
/** Changed on another phone in the meantime. */
const NEWER = { ...CARD, title: 'Engineer', brandLogoUrl: `${CDN}/p/abc-brand?v=2` };

for (const signIn of ['signInWithApple', 'signInWithLinkedIn']) {
  for (const [what, change, pictures] of [['another name', { name: 'Eve' }, {}], ['the photo removed', { photoUrl: null }, { photoUrl: null }]]) {
    test(`${what} without a connection, then ${signIn}: still on the phone, and it goes out with the next Save`, async () => {
      const state = { online: false, card: { ...NEWER } }, mine = { ...CARD, userId: undefined };
      const p = await phone({ cards: [mine], server: accountServer(state) });
      await p.lib('sync').updateCardSynced({ ...mine, ...change }, mine);
      state.online = true;
      await p.lib('auth')[signIn]();
      const { name, photoUrl } = { ...CARD, ...change };
      // A picture that was not changed here is the server's.
      assert.deepEqual(p.cards().map(c => [c.name, c.photoUrl, c.brandLogoUrl, c.userId]), [[name, photoUrl, NEWER.brandLogoUrl, 'u1']]);
      await button((await edit('c1'))(), 'Save changes').onPress();
      assert.deepEqual(p.calls('PATCH').map(sent), [pictures, pictures]);
      assert.deepEqual([state.card.name, state.card.photoUrl], [name, photoUrl]);
      assert.equal(p.cards()[0].unsent, undefined);
    });
  }

  test(`a photo that has not gone up yet, then ${signIn}: it stays, with the server's newer details, and goes up`, async () => {
    const state = { online: true, card: { ...NEWER } };
    const p = await phone({ cards: [{ ...CARD, photoUrl: 'file:///new.jpg' }], server: accountServer(state) });
    await p.lib('auth')[signIn]();
    assert.deepEqual(p.cards().map(c => [c.photoUrl, c.title, c.brandLogoUrl]), [['file:///new.jpg', 'Engineer', NEWER.brandLogoUrl]]);
    await openTab('index');
    assert.notEqual(state.card.photoUrl, CARD.photoUrl);
    assert.equal(p.cards()[0].photoUrl, state.card.photoUrl);
  });
}

for (const [winner, name] of [['remote', 'Eve'], ['local', 'Ada L']]) {
  test(`merge, "${winner}" is chosen, the account's card has an edit the server did not answer: the phone then shows ${name}`, async () => {
    const other = { ...CARD, id: 'c0', name: 'Ada L', userId: undefined };
    const p = await phone({ signedIn: true, cards: [other, { ...CARD, name: 'Eve', unsent: [] }],
      server: accountCards(CARD).server });
    await p.lib('auth').resolveConflict({ slug: 'abc', local: other, remote: CARD }, winner);
    assert.deepEqual(p.cards().map(c => [c.id, c.name]), [['c1', name]]);
  });
}

// ── Two versions of one card: this phone's and the account's ─────────

/** The card of this phone: the same link as CARD, another id. */
const HERE = { ...CARD, id: 'c0', userId: undefined, name: 'Ada L' };
/** Opens the page where the user chooses. */
async function mergePage() {
  const screen = mount(require(path.join(ROOT, 'app/merge.tsx')).default);
  screen();
  await quiet();
  return screen;
}
const choose = (screen, id, winner) => nodes(screen()).find(n => n.props.conflict?.local.id === id).props.onChoose(winner);
const byId = cards => Object.fromEntries(cards.map(c => [c.id, c.name]));

const saysSynced = async () => nodes((await openTab('account'))()).some(n => n.type === 'Text' && text(n) === 'Synced');

for (const how of ['Apple', 'LinkedIn']) {
  test(`sign in with ${how}, a card differs: the page to choose opens, and to leave it changes nothing`, async () => {
    const s = accountCards(CARD);
    const p = await phone({ cards: [HERE], server: s.server });
    const tab = await openTab('account');
    await signInButton(tab(), how).onPress();
    assert.equal(env.pushed, '/merge');
    assert.deepEqual(env.alerts, []);
    const screen = await mergePage();
    assert.equal(button(screen(), 'Save').disabled, true, 'nothing is chosen yet');
    button(screen(), 'Decide later').onPress();
    assert.equal(env.left, true);
    assert.deepEqual(byId(p.cards()), { c0: 'Ada L', c1: 'Ada' });
    assert.deepEqual(byId(s.cards), { c1: 'Ada' });

    // The choice stays open, also when the app is started again.
    env.pushed = undefined;
    restart();
    await require(path.join(ROOT, 'lib/auth.ts')).bootAuth();
    const again = (await openTab('account'))();
    assert.ok(!nodes(again).some(n => n.type === 'Text' && text(n) === 'Synced'));
    nodes(again).find(n => n.props.testID === 'account-merge').props.onPress();
    assert.equal(env.pushed, '/merge');
  });

  test(`sign in with ${how}, no card differs: no question, and the card is here once`, async () => {
    const p = await phone({ cards: [{ ...HERE, name: 'Ada', photoUrl: undefined }], server: accountCards(CARD).server });
    const tab = await openTab('account');
    await signInButton(tab(), how).onPress();
    assert.equal(env.pushed, undefined);
    assert.deepEqual(p.cards().map(c => [c.id, c.photoUrl]), [['c1', CARD.photoUrl]]);
    assert.equal(await saysSynced(), true);
  });
}

for (const lost of ['the request', 'the answer']) {
  test(`${lost} that attaches the cards gets lost at the sign-in: the Cards tab makes up for it`, async () => {
    const card = { ...CARD, userId: undefined };
    let network = false;
    const p = await phone({ cards: [card], server: c => {
      if (c.url.endsWith('/v1/cards/claim')) {
        if (network || lost === 'the answer') card.userId = 'u1';
        if (!network) unreachable();
        return { body: { claimed: ['c1'], userCards: [card] } };
      }
      if (c.url.endsWith('/v1/cards') && c.method === 'GET') return { body: [card] };
      return accountServer({ online: true })(c);
    } });
    const tab = await openTab('account');
    await signInButton(tab(), 'LinkedIn').onPress();
    assert.deepEqual([p.signedIn(), await saysSynced(), env.alerts], [true, false, []]);

    network = true;
    await p.lib('sync').listCardsRemoteOrLocal();
    await quiet();
    assert.deepEqual([card.userId, p.cards().map(c => [c.id, c.userId])], ['u1', [['c1', 'u1']]]);
    env.calls = [];
    await p.lib('sync').listCardsRemoteOrLocal();
    await quiet();
    assert.deepEqual(env.calls.filter(c => c.url.endsWith('/claim')), [], 'once is enough');
    assert.equal(await saysSynced(), true);
  });
}

/** A signed-in phone with a card that is not in the account yet. claim() lets the server answer. */
async function notAttached(claim, ...more) {
  const there = { ...CARD, userId: undefined };
  const s = { asked: 0 };
  const answered = new Promise(resolve => { s.claim = resolve; });
  s.p = await phone({ signedIn: true, cards: [{ ...there }, ...more], server: async c => {
    if (c.url.endsWith('/v1/cards/claim')) {
      s.asked++;
      const body = { claimed: ['c1'], userCards: [{ ...there, userId: 'u1' }] }; // as the card was when it was asked
      await answered;
      return claim?.() ?? { body };
    }
    if (c.url.endsWith('/v1/cards') && c.method === 'GET') return { body: [there] };
    if (c.method === 'PATCH') return { body: Object.assign(there, c.body) };
    return { status: 204 };
  } });
  return s;
}

test('the Cards tab does not wait until the cards are attached', async () => {
  const s = await notAttached();
  assert.deepEqual((await s.p.lib('sync').listCardsRemoteOrLocal()).cards.map(c => c.id), ['c1']);
  await quiet();
  assert.equal(s.asked, 1);
});

test('the server refuses to attach the cards: the Cards tab shows them all the same', async () => {
  const s = await notAttached(() => ({ status: 500 }));
  s.claim();
  assert.deepEqual((await s.p.lib('sync').listCardsRemoteOrLocal()).cards.map(c => c.id), ['c1']);
  await quiet();
  assert.deepEqual([s.asked, env.alerts, await saysSynced()], [1, [], false]);
});

test('a card is changed before the server has attached it: the change stays', async () => {
  const s = await notAttached();
  await s.p.lib('sync').listCardsRemoteOrLocal();
  await quiet();
  await rename(await edit('c1'), 'Ada', 'Eve');
  s.claim();
  await quiet();
  assert.deepEqual(s.p.cards().map(c => [c.name, c.userId]), [['Eve', 'u1']]);
});

test('a card is deleted before the server has attached it: it does not come back', async () => {
  const s = await notAttached();
  await s.p.lib('sync').listCardsRemoteOrLocal();
  await quiet();
  await s.p.lib('sync').deleteCardSynced(s.p.cards()[0]);
  s.claim();
  await quiet();
  assert.deepEqual(s.p.cards(), []);
});

test('the account is deleted while a card is not in it yet: the card is attached first, and goes with it', async () => {
  const s = await notAttached();
  s.claim();
  await s.p.lib('auth').deleteAccount();
  assert.deepEqual(env.calls.map(c => `${c.method} ${new URL(c.url).pathname}`), ['POST /v1/cards/claim', 'DELETE /v1/users/me']);
  assert.deepEqual(s.p.cards(), []);
});

/** Taps "Delete account" and confirms. */
async function deleteOnTab() {
  const tab = await openTab('account');
  button(tab(), 'Delete account').onPress();
  await answer('Delete account');
  await quiet();
}

for (const [why, claim] of [['no network', unreachable], ['the server fails', refuses(500)]]) {
  test(`the account is deleted while a card is not in it yet, ${why}: nothing is deleted or published, and the user is told`, async () => {
    const s = await notAttached(claim, UNSENT(1));
    s.claim();
    await deleteOnTab();
    assert.deepEqual([s.p.calls('DELETE'), s.p.cards().length, s.p.signedIn()], [[], 2, true]);
    assert.equal(env.alerts.at(-1).title, 'Account not deleted');
    await openTab('index');
    assert.deepEqual(s.p.calls('POST').filter(c => !c.url.endsWith('/claim')), [], 'the user asked for the deletion');
  });
}

for (const [what, taps, title, left] of [
  ['the session has ended', 1, 'You have been signed out', ['Ada', 'Eve']],
  ['a second time, the first answer got lost', 2, 'Account deleted', ['Eve']],
]) {
  test(`the account is deleted while a card is not in it, ${what}: it comes to an end, and the user is told`, { timeout: 5000 }, async () => {
    let refused = taps === 1;
    const p = await phone({ signedIn: true, cards: [CARD, { ...CARD, id: 'c3', slug: 'eve', name: 'Eve', userId: undefined }], server: c => {
      if (refused) return { status: 401 };
      if (c.method === 'DELETE') { refused = true; unreachable(); }
      return { body: { claimed: [], userCards: [] } }; // the card is not this phone's
    } });
    for (let i = 0; i < taps; i++) await deleteOnTab();
    assert.deepEqual([env.alerts.at(-1).title, p.signedIn(), p.cards().map(c => c.name)], [title, false, left]);
  });
}

test('two versions of a card are on the phone: the server is not asked to attach one, and the account can be deleted', async () => {
  const p = await phone({ signedIn: true, cards: [CARD, HERE], server: c => (c.method === 'DELETE' ? { status: 204 } : c.method === 'GET' ? { body: [CARD] } : { status: 500 }) });
  await p.lib('sync').listCardsRemoteOrLocal();
  await quiet();
  await p.lib('auth').deleteAccount();
  assert.deepEqual([p.calls('POST'), p.calls('DELETE').length, p.cards()], [[], 1, []]);
});

test('the account may be deleted already, and a card cannot be attached: the user does not read that it is not deleted', async () => {
  let network = true;
  const p = await phone({ signedIn: true, cards: [CARD, { ...CARD, id: 'c3', slug: 'eve', userId: undefined }], server: c => {
    if (!network || c.method === 'DELETE') { network = false; unreachable(); }
    return { body: { claimed: [], userCards: [] } };
  } });
  await deleteOnTab();
  await deleteOnTab();
  assert.deepEqual([p.calls('DELETE').length, env.alerts.at(-1).title], [1, 'Deletion not confirmed']);
});

test('the cards cannot be read while one is attached before the deletion: the user reads what helps', async () => {
  const s = await notAttached(() => { env.unreadable = ['cards.v1']; });
  s.claim();
  await deleteOnTab();
  const { title, text: words } = env.alerts.at(-1);
  assert.deepEqual([s.p.calls('DELETE'), title], [[], 'Account not deleted']);
  assert.match(words, /could not read.*open it again/);
});

for (const [what, cards] of [
  ['a card that never reached the server', [{ ...CARD, userId: 'u1' }, { ...CARD, id: 'c2', slug: undefined, userId: undefined }]],
  ['a card of another account', [{ ...CARD, userId: 'u1' }, { ...CARD, id: 'c2', slug: 'other', userId: 'u2' }]],
]) {
  test(`${what} is on the phone: the Account tab does not say "Synced"`, async () => {
    const p = await phone({ signedIn: true, cards });
    assert.equal(await saysSynced(), false);
    env.storage.set('cards.v1', JSON.stringify([cards[0]]));
    assert.equal(await saysSynced(), true, 'without it');
    assert.equal(p.cards().length, 1);
  });
}

test('the session is refused while the sign-in attaches the cards: the user is told', async () => {
  const s = accountCards(CARD);
  s.way = c => (c.url.endsWith('/v1/cards/claim') ? { status: 401 } : undefined);
  const p = await phone({ cards: [HERE], server: s.server });
  const tab = await openTab('account');
  await signInButton(tab(), 'LinkedIn').onPress();
  assert.deepEqual([p.signedIn(), env.alerts.length], [false, 1]);
});

test('the page to choose shows what is different, and only that', async () => {
  await phone({ signedIn: true, cards: [{ ...HERE, title: 'Engineer', photoUrl: 'file:///new.jpg' }], server: accountCards(CARD).server });
  const row = nodes((await mergePage())()).find(n => n.props.conflict);
  const drawn = nodes(row.type(row.props));
  const lines = drawn.filter(n => n.type === 'Text').map(text).filter(t => /^\w+: /.test(t));
  assert.deepEqual(lines, ['Name: Ada L', 'Title: Engineer', 'Photo: ', 'Name: Ada', 'Title: none', 'Photo: ']);
  assert.deepEqual(drawn.filter(n => n.type === 'Image').map(n => n.props.source.uri), ['file:///new.jpg', CARD.photoUrl]);
});

for (const [winner, here, there] of [
  ['remote', { c1: 'Ada' }, { c1: 'Ada' }],
  ['local', { c1: 'Ada L' }, { c1: 'Ada L' }],
  ['both', { c1: 'Ada', n1: 'Ada L' }, { c1: 'Ada', n1: 'Ada L' }],
]) {
  const save = async () => {
    const s = accountCards(CARD);
    const p = await phone({ signedIn: true, cards: [{ ...HERE, photoUrl: 'file:///new.jpg' }], server: s.server });
    const screen = await mergePage();
    choose(screen, 'c0', winner);
    return { s, p, screen, press: () => button(screen(), 'Save').onPress() };
  };

  test(`"${winner}" is chosen: the phone and the account have the same, and a new photo goes up with it`, async () => {
    const { s, p, press } = await save();
    await press();
    assert.equal(env.left, true);
    assert.deepEqual([byId(p.cards()), byId(s.cards)], [here, there]);
    await openTab('index');
    await quiet();
    const photos = cards => Object.fromEntries(cards.map(c => [c.name, c.photoUrl]));
    assert.deepEqual(photos(p.cards()), photos(s.cards));
    if (winner !== 'local') assert.equal(photos(s.cards).Ada, CARD.photoUrl);
    if (winner !== 'remote') assert.match(photos(s.cards)['Ada L'], winner === 'local' ? /\/p\/abc\?v=9/ : /\/p\/new1\?v=9/);
  });

  for (const [why, fail] of [
    ['no connection', s => { s.way = unreachable; }],
    ['503', s => { s.way = refuses(503); }],
    ['200, but it could not be done', s => { s.busy = true; }],
  ]) {
    test(`"${winner}" is chosen, ${why}: both versions stay, the user is told, and the next try does it`, async () => {
      const { s, p, screen, press } = await save();
      fail(s);
      await press();
      assert.equal(env.left, false);
      assert.deepEqual(env.alerts.map(a => a.title), ['Not saved']);
      assert.match(env.alerts[0].text, /^The server did not answer.* Both versions are still on this phone\.$/);
      assert.deepEqual([byId(p.cards()), byId(s.cards)], [{ c0: 'Ada L', c1: 'Ada' }, { c1: 'Ada' }]);
      s.way = s.busy = undefined;
      assert.equal(button(screen(), 'Save').disabled, false);
      await press();
      assert.equal(env.left, true);
      assert.deepEqual([byId(p.cards()), byId(s.cards)], [here, there]);
    });
  }

  test(`"${winner}" is chosen and only the answer gets lost: the next try makes no second card`, async () => {
    const { s, p, press } = await save();
    s.lose = true;
    await press();
    assert.equal(env.left, false);
    s.lose = false;
    await press();
    assert.equal(env.left, true);
    assert.deepEqual([byId(p.cards()), byId(s.cards)], [here, there]);
  });
}

for (const lost of [false, true]) {
  test(`"both" is chosen and the account has a third card with the same details and a photo${lost ? ', the answer gets lost' : ''}: it keeps its photo`, async () => {
    const link = 'https://media.example/ada.jpg', third = { ...HERE, id: 'c3', slug: 'ghi', userId: 'u1', photoUrl: `${CDN}/p/ghi?v=1` };
    const s = accountCards({ ...CARD, photoUrl: link }, third);
    const p = await phone({ signedIn: true, cards: [{ ...HERE, photoUrl: 'file:///new.jpg' }], server: s.server });
    const screen = await mergePage();
    choose(screen, 'c0', 'both');
    s.lose = lost;
    if (lost) await button(screen(), 'Save').onPress();
    s.lose = false;
    await button(screen(), 'Save').onPress();
    assert.equal(env.left, true);
    await openTab('index');
    const photos = cards => Object.fromEntries(cards.map(c => [c.id, c.photoUrl]));
    const { n2, ...others } = photos(s.cards);
    assert.deepEqual(others, { c1: link, c3: third.photoUrl });
    assert.match(n2, /\/p\/new2\?v=9/);
    assert.deepEqual(photos(p.cards()), photos(s.cards));
  });
}

test('a choice is open from an earlier session: its row does nothing while the user signs in again', async () => {
  const go = {}, s = accountCards(CARD);
  await phone({ signedIn: true, cards: [HERE, CARD], server: async c => {
    if (c.url.endsWith('/v1/cards/claim')) await new Promise(r => { go.claim = r; });
    return s.server(c);
  } });
  const tab = await openTab('account');
  const row = () => nodes(tab()).find(n => n.props.testID === 'account-merge').props;
  assert.equal(row().disabled, false);
  await button(tab(), 'Sign out').onPress();
  const signing = appleButton(tab()).onPress();
  await comes('the claim', () => go.claim);
  assert.equal(row().disabled, true, 'or two pages to choose are open');
  go.claim();
  await signing;
  assert.deepEqual([env.pushed, row().disabled], ['/merge', false]);
});

test('two cards differ and the server does only the first: the second stays to choose', async () => {
  const s = accountCards(CARD, { ...CARD, id: 'c2', slug: 'def', name: 'Bea' });
  const p = await phone({ signedIn: true, cards: [HERE, { ...HERE, id: 'c9', slug: 'def', name: 'Bea L' }], server: s.server });
  const screen = await mergePage();
  choose(screen, 'c0', 'local');
  assert.equal(button(screen(), 'Save').disabled, true, 'one of two is chosen');
  choose(screen, 'c9', 'local');
  s.way = c => (JSON.stringify(c.body?.conflicts ?? '').includes('def') ? { status: 503 } : undefined);
  await button(screen(), 'Save').onPress();
  assert.deepEqual(nodes(screen()).filter(n => n.props.conflict).map(n => n.props.conflict.slug), ['def']);
  assert.deepEqual(byId(p.cards()), { c1: 'Ada L', c2: 'Bea', c9: 'Bea L' });
  assert.equal(env.left, false);
});

test('the page to choose cannot ask the server: it says so, and tries again', async () => {
  const s = accountCards(CARD);
  s.way = unreachable;
  const p = await phone({ signedIn: true, cards: [HERE], server: s.server });
  const screen = await mergePage();
  assert.ok(nodes(screen()).some(n => n.type === 'Text' && /^The server did not answer/.test(text(n))));
  assert.ok(button(screen(), 'Decide later'));
  assert.deepEqual(byId(p.cards()), { c0: 'Ada L' });
  s.way = undefined;
  button(screen(), 'Try again').onPress();
  await quiet();
  assert.equal(nodes(screen()).filter(n => n.props.conflict).length, 1);
});

test('two versions of a card and a new photo on one: it does not go up before the user has chosen', async () => {
  const s = accountCards(CARD);
  const p = await phone({ signedIn: true, cards: [{ ...HERE, photoUrl: 'file:///new.jpg' }, CARD], server: s.server });
  await openTab('index');
  assert.match(await p.lib('sync').sendPictures('c0'), /Choose on the Account tab/);
  assert.deepEqual([p.calls('PUT'), p.calls('PATCH'), s.cards[0].photoUrl], [[], [], CARD.photoUrl]);
});

// ── LinkedIn on the form ─────────────────────────────────────────────

test('import from LinkedIn: the link is in the form, no e-mail domain goes to a logo service', async () => {
  const p = await phone({ cards: [{ ...CARD, brandLogoUrl: undefined }], server: c => (c.url.includes('/authorize') ? { body: { url: 'https://linkedin.test' } }
    : c.url.includes('/result') ? { body: { sub: '1', name: 'Ada', email: 'ada@engines.example', picture: 'https://media.example/ada.jpg' } }
      : c.url.endsWith('/v1/enrich/linkedin') ? { body: { company: 'Engines', companyDomain: 'engines.example', linkedinUrl: 'https://www.linkedin.com/in/ada' } }
        : patched(c)) });
  env.typed = 'https://www.linkedin.com/in/ada';
  const form = await edit('c1');
  await button(form(), 'Import from LinkedIn').onPress();
  await button(form(), 'Save changes').onPress();
  const { body } = p.calls('PATCH')[0];
  assert.equal(body.company, 'Engines');
  assert.equal(body.photoUrl, 'https://media.example/ada.jpg');
  assert.deepEqual(body.socials, [{ kind: 'linkedin', url: 'https://www.linkedin.com/in/ada' }]);
  assert.doesNotMatch(JSON.stringify(p.cards()) + JSON.stringify(body), /clearbit/);
  assert.ok(input(form, 'https://www.linkedin.com/in/ada'), 'the link is not in the form');
});

for (const [typed, saved] of [['', undefined], ['  ', undefined], ['linkedin.com/in/eve/', 'https://www.linkedin.com/in/eve'], ['eve', 'https://www.linkedin.com/in/eve'],
  ['linkedin.com/company/x', 'https://linkedin.com/company/x'], ['https://de.linkedin.com/in/eve', 'https://de.linkedin.com/in/eve']]) {
  test(`LinkedIn link changed to "${typed}": saved as ${saved}, the other links stay`, async () => {
    const site = { kind: 'website', url: 'https://ada.example' }, link = { kind: 'linkedin', url: 'https://www.linkedin.com/in/ada' };
    const p = await phone({ cards: [{ ...CARD, socials: [link, site] }], server: patched });
    const form = await edit('c1');
    const field = input(form, link.url);
    assert.ok(field, 'the link is not in the form');
    field.onChangeText(typed);
    await button(form(), 'Save changes').onPress();
    assert.deepEqual(p.calls('PATCH')[0].body.socials, saved ? [site, { kind: 'linkedin', url: saved }] : [site]);
  });
}

test('merge: the version of this phone is sent without its file: addresses and its times', async () => {
  const p = await phone({ signedIn: true, server: accountCards(CARD).server });
  await p.lib('auth').resolveConflict({ slug: 'abc', local: { ...HERE, name: 'Ada', photoUrl: 'file:///p.jpg' }, remote: CARD }, 'local');
  assert.match(JSON.stringify(env.calls.map(c => c.body)), /"name":"Ada"/);
  assert.doesNotMatch(JSON.stringify(env.calls.map(c => c.body)), /file:|createdAt|updatedAt/);
});

for (const [what, mine, sentLogo] of [
  ['with a logo from the service that no longer exists', { brandLogoUrl: DEAD }, CARD.brandLogoUrl],
  ['with a logo that is still a file', { brandLogoUrl: 'file:///l.jpg' }, CARD.brandLogoUrl],
  ['whose logo was removed here without a connection', { brandLogoUrl: null, unsent: ['brandLogoUrl'] }, null],
]) {
  test(`merge, the version of this phone wins, ${what}: the logo sent is ${sentLogo}`, async () => {
    const local = { ...CARD, id: 'c0', userId: undefined, name: 'Ada L', photoUrl: 'https://media.example/ada.jpg', ...mine };
    const p = await phone({ signedIn: true, cards: [local, CARD], server: accountCards(CARD).server });
    const screen = await mergePage();
    choose(screen, 'c0', 'local');
    await button(screen(), 'Save').onPress();
    const [{ winner, local: out }] = p.calls('POST').at(-1).body.conflicts;
    assert.deepEqual([winner, out.name, out.photoUrl, out.brandLogoUrl], ['local', 'Ada L', 'https://media.example/ada.jpg', sentLogo]);
  });
}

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

const appState = async s => { for (const fn of env.app) fn(s); await quiet(); };
const list = screen => nodes(screen()).find(n => n.type === 'FlatList').props;
for (const [how, wake] of [
  ['the app comes back to the front', () => appState('active')],
  ['a tap on "syncing"', async screen => { list(screen).renderItem({ item: list(screen).data[0] }).props.onSend(); await quiet(); }],
]) {
  test(`Cards tab open, ${how}: a card made offline is sent; nothing is asked after the tab was left`, async () => {
    const { cards, server } = memory();
    let online = false;
    const p = await phone({ server: c => (online ? server(c) : unreachable()) });
    await p.lib('sync').createCardSynced(DRAFT);
    const screen = mount(require(path.join(ROOT, 'app/(tabs)/index.tsx')).default);
    screen();
    await quiet();
    online = true;
    await appState('background');
    assert.equal(cards.length, 0);
    await wake(screen);
    assert.equal(cards.length, 1);
    assert.equal(list(screen).data[0].slug, 's1');
    env.blur();
    const before = env.calls.length;
    await appState('active');
    assert.equal(env.calls.length, before);
  });
}

// ── The card and the size of the iPhone ──────────────────────────────

const styleOf = n => Object.assign({}, ...[n.props.style].flat(9).filter(Boolean));
/** The card on a page of this size, after iOS has said how high its two parts with text are. The heights
 *  are those of a picture of an iPhone 16 Pro at the normal text size. `needs`: how high the whole page is. */
function cardOn(width, height, { logo = false, who = 108, mode = 53.4 } = {}) {
  const { CardView } = require(path.join(ROOT, 'components/CardView.tsx'));
  const card = { ...CARD, title: 'Architect', brandLogoUrl: logo ? CARD.brandLogoUrl : undefined };
  const screen = mount(() => CardView({ card, qrMode: 'online', onQrModeChange() {}, pageWidth: width, pageHeight: height, onSend() {} }));
  nodes(screen()).filter(n => n.props.onLayout).forEach((n, i) => n.props.onLayout({ nativeEvent: { layout: { height: [who, mode][i] } } }));
  const page = screen(), all = nodes(page), surface = page.props.children;
  const texts = all.filter(n => n.props.onLayout);
  const high = n => {
    const s = styleOf(n), own = n === texts[0] ? who : n === texts[1] ? mode : s.height;
    return (s.marginTop ?? 0) + (s.marginBottom ?? 0) + (own ?? Math.max(s.minHeight ?? 0, ...nodes(n.props.children).map(high)));
  };
  const parts = surface.props.children.filter(Boolean), pad = page.props.contentContainerStyle, s = styleOf(surface);
  return {
    page, qr: all.find(n => n.type === 'QRCode').props.size, photo: styleOf(all.find(n => n.props.source?.uri === CARD.photoUrl)).height,
    up: -6 - styleOf(parts[1]).marginTop,
    needs: pad.paddingTop + s.paddingTop + parts.reduce((sum, n) => sum + high(n), s.gap * (parts.length - 1)) + s.paddingBottom + pad.paddingBottom,
  };
}

// The space for a card between the header and the tabs. The row of dots under two or more cards takes 30.
// Then: the QR code, the photo and how far the photo moved up, for one card and for several with a logo.
for (const [phoneName, width, height, one, several] of [
  ['SE', 375, 533, [221, 64, 44], [187, 64, 44]],
  ['13 mini', 375, 614, [240, 112, 30], [240, 92, 44]],
  ['16', 393, 645, [240, 112, 0], [240, 112, 33]],
  ['16e', 390, 649, [240, 112, 0], [240, 112, 29]],
  ['16 Pro', 402, 664, [240, 112, 0], [240, 112, 14]],
  ['16 Plus', 430, 725, [240, 112, 0], [240, 112, 0]],
  ['16 Pro Max', 440, 746, [240, 112, 0], [240, 112, 0]],
]) {
  test(`iPhone ${phoneName}: the whole card is on the page, with a QR code of ${one[0]} down to ${several[0]}`, () => {
    const sizes = [];
    for (const dots of [0, 30]) {
      for (const logo of [false, true]) {
        const card = cardOn(width, height - dots, { logo });
        assert.ok(card.needs <= height - dots, `${card.needs} on ${height - dots}, logo: ${logo}`);
        sizes.push([card.qr, card.photo, card.up]);
      }
    }
    assert.deepEqual([sizes[0], sizes[3]], [one, several]);
  });
}

for (const tab of ['index', 'scanned', 'inbox', 'account']) {
  test(`tab ${tab}: no empty strip above the tab bar, signed in or not`, async () => {
    for (const signedIn of [false, true]) {
      await phone({ signedIn, server: unreachable });
      const page = (await openTab(tab))();
      assert.deepEqual([page.type, page.props.edges], ['SafeAreaView', ['top']]);
    }
  });
}

test('very large text: the card scrolls up and down, and its QR code stays large enough to scan', () => {
  const { page, needs, qr } = cardOn(375, 533, { who: 218, mode: 220 });
  assert.ok(needs > 533);
  assert.equal(page.type, 'ScrollView');
  assert.equal(page.props.horizontal, undefined);
  assert.equal(styleOf(page).height, 533);
  assert.equal(qr, 180);
});

test('Cards tab: a card gets the space that is there, also when it changes', async () => {
  await phone({ cards: [CARD], server: unreachable });
  const screen = await openTab('index');
  for (const height of [533, 503]) {
    list(screen).onLayout({ nativeEvent: { layout: { height } } });
    assert.equal(list(screen).renderItem({ item: CARD }).props.pageHeight, height);
  }
});

test('"syncing" can be tapped to send the card now, "not sent" waits for an edit', async () => {
  await phone();
  let taps = 0;
  const wallet = card => nodes(cardView(card, () => { taps++; })).find(n => n.props.testID === 'card-action-wallet').props;
  assert.ok(!wallet(DRAFT).disabled, 'the button is off');
  wallet(DRAFT).onPress();
  assert.equal(taps, 1);
  assert.equal(wallet({ ...DRAFT, refused: 'No.' }).disabled, true);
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

for (const [how, name, inLog] of [['Share as vCard', 'Ada Lovelace', /Ada|Lovelace/], ['Share as QR image', 'Ada Lovelace', /Ada|Lovelace/], ['Share as vCard', 'Zoë', /Zo/]]) {
  test(`${how} of ${name} fails: the name is not in the log, with or without the ending of the file`, async () => {
    await phone();
    env.shareFails = true;
    nodes(cardView({ ...DRAFT, name })).find(n => n.props.testID === 'card-action-share').props.onPress();
    await answer(how);
    await quiet();
    assert.equal(env.alerts.at(-1).title, 'Share failed');
    assert.match(env.logged, /could not be opened.*is damaged/);
    assert.match(env.logged, /share-(vcard|qr)/);
    assert.doesNotMatch(env.logged, inLog);
  });
}

test('two names are shared, one begins with the other: nothing of the longer one is in the log', async () => {
  const p = await phone();
  env.shareFails = true;
  for (const name of ['Ada', 'Ada Lovelace']) {
    await p.lib('telemetry').trace('share-vcard', {}, () => p.lib('share').shareVCard({ ...DRAFT, name })).catch(() => {});
  }
  assert.match(env.logged, /is damaged/);
  assert.doesNotMatch(env.logged, /Ada|Lovelace/);
});

test('a name without letters of the alphabet leaves the log readable', async () => {
  const p = await phone();
  env.shareFails = true;
  await p.lib('telemetry').trace('share-vcard', {}, () => p.lib('share').shareVCard({ ...DRAFT, name: '李' })).catch(() => {});
  await p.lib('telemetry').postCrash({ where: 'edit_card' });
  assert.match(env.logged, /edit_card/);
});

test('a file name in the stack of an error stays out of the log', async () => {
  await phone();
  const failed = Object.assign(new Error('no space'), { stack: 'at write\nAda_Lovelace.png:1' });
  await require(path.join(ROOT, 'lib/telemetry.ts')).trace('share-qr', {}, async () => { throw failed; }).catch(() => {});
  assert.match(env.logged, /share-qr.*no space/);
  assert.doesNotMatch(env.logged, /Ada|Lovelace/);
});

// ── Scanned contacts ─────────────────────────────────────────────────

/** Holds the camera over a QR code and returns what the next screen gets. */
async function scanCode(data) {
  const screen = mount(require(path.join(ROOT, 'app/scan.tsx')).default);
  await nodes(screen()).find(n => n.type === 'CameraView').props.onBarcodeScanned({ data });
  return env.went?.params;
}

test('scan of a card whose photo was removed: no photo', async () => {
  await phone({ server: () => ({ body: { ...CARD, photoUrl: undefined } }) });
  const got = await scanCode('https://web.test/c/abc');
  assert.equal(got.slug, 'abc');
  assert.equal(got.photoUrl, '');
});

const VCARD = 'BEGIN:VCARD\r\nFN:Third Party\r\n';
for (const [what, data, slug] of [
  ['our card page', 'https://web.test/c/abc', 'abc'],
  ['our QR code', 'https://api.test/v/abc', 'abc'],
  ['a contact with our card page', `${VCARD}URL;TYPE=WORK:https://web.test/c/abc\r\nEND:VCARD`, 'abc'],
  ['a contact with a page elsewhere', `${VCARD}URL:https://elsewhere.test/c/abc\r\nEND:VCARD`, ''],
  ['a page elsewhere', 'https://elsewhere.test/c/abc', undefined],
  ['a page elsewhere that names ours', 'https://elsewhere.test/?u=https://web.test/c/abc', undefined],
]) {
  test(`scan of ${what}: card code ${slug}`, async () => {
    const p = await phone({ server: () => ({ body: CARD }) });
    assert.equal((await scanCode(data))?.slug, slug);
    if (!slug) assert.deepEqual(p.calls('GET'), []);
  });
}

for (const [location, asked, shown] of [[false, ['place', 'calendar'], []], [undefined, ['calendar'], []], [true, ['place', 'calendar'], ['London']]]) {
  test(`location ${location ? 'allowed' : location === false ? 'refused' : 'refused earlier'}: the calendar is asked for all the same`, async () => {
    await phone();
    Object.assign(env, { mayLocate: location, mayRead: true });
    const screen = mount(require(path.join(ROOT, 'app/scan/save.tsx')).default);
    screen();
    await quiet();
    assert.deepEqual(env.asked, asked);
    const texts = nodes(screen()).filter(n => n.type === 'Text').map(text);
    for (const t of ['Fair', ...shown]) assert.ok(texts.includes(t), `"${t}" is not on the screen`);
  });
}

for (const [what, from, to, sent] of [['is on', -60, 60, 'Fair'], ['ended 20 minutes ago', -80, -20], ['starts in 25 minutes', 25, 60]]) {
  test(`a calendar event that ${what} ${sent ? 'goes' : 'does not go'} to the server with a scan`, async () => {
    const p = await phone({ signedIn: true, server: () => ({ body: { id: 's1' } }) });
    Object.assign(env, { params: { slug: 'abc', name: 'Ada' }, mayRead: true, events: [event('Fair', from, to)] });
    const screen = mount(require(path.join(ROOT, 'app/scan/save.tsx')).default);
    screen();
    await quiet();
    await button(screen(), 'Save').onPress();
    assert.equal(p.calls('POST').find(c => c.url.endsWith('/v1/scans')).body.eventName, sent);
  });
}

for (const [what, events, met] of [
  ['a holiday', [wholeDay('Christmas Day', 'holidays')], undefined],
  ['a holiday from the calendar account', [wholeDay('Christmas Day', 'holidays of the account')], undefined],
  ['a birthday', [wholeDay('Birthday of Bob', 'birthdays')], undefined],
  ['a birthday with a time', [event('Birthday of Bob', -60, 60, 'birthdays')], undefined],
  ['a holiday and a trade fair of the user', [wholeDay('Christmas Day', 'holidays'), wholeDay('Trade fair', 'own')], 'Trade fair'],
  ['a trade fair and a talk', [wholeDay('Trade fair', 'own'), event('Talk', -10, 20)], 'Talk'],
  ['a talk from a subscribed programme', [event('Talk', -10, 20, 'holidays')], 'Talk'],
]) {
  test(`scan on a day with ${what}: the event is ${met}`, async () => {
    await phone();
    Object.assign(env, { mayRead: true, events });
    const screen = mount(require(path.join(ROOT, 'app/scan/save.tsx')).default);
    screen();
    await quiet();
    const texts = nodes(screen()).filter(n => n.type === 'Text').map(text);
    assert.deepEqual(events.map(e => e.title).filter(t => texts.includes(t)), met ? [met] : []);
  });
}

for (const page of ['save', '[id]']) {
  test(`scan/${page}: a tag that is typed and not confirmed is saved too`, async () => {
    const p = await phone({ ...STORED, server: scanServer().server });
    env.params = page === 'save' ? { slug: 'abc', name: 'Ada' } : { id: 's2' };
    const screen = mount(require(path.join(ROOT, `app/scan/${page}.tsx`)).default);
    screen();
    await quiet();
    const field = () => nodes(screen()).find(n => n.type === 'TextInput' && n.props.placeholder === '+ Add tag').props;
    for (const _ of [1, 2]) {
      field().onChangeText('first');
      field().onSubmitEditing();
    }
    field().onChangeText(' trade fair ');
    await button(screen(), 'Save').onPress();
    const saved = (await p.lib('scans').listScans()).find(s => (page === 'save' ? s.targetSlug === 'abc' : s.id === 's2'));
    assert.deepEqual(saved.tags.slice(-2), ['first', 'trade fair']);
    assert.equal(saved.tags.filter(t => t === 'first').length, 1);
  });
}

for (const [tab, title, signedIn] of [
  ['index', 'No cards yet', false], ['scanned', 'No scanned cards yet', false], ['inbox', 'Sign in to see your inbox', false], ['inbox', 'No activity yet', true],
]) {
  test(`"${title}": the page can be scrolled, for very large text`, async () => {
    await phone({ signedIn, server: refuses(500) });
    const screen = await openTab(tab);
    const page = nodes(screen()).find(n => n.type === 'ScrollView' && n.props.contentContainerStyle?.flexGrow === 1);
    assert.ok(text(page).includes(title));
  });
}

test('camera not asked for yet: the button says Continue and leads to the question of iOS', async () => {
  await phone();
  env.camera = { granted: false, canAskAgain: true };
  const screen = mount(require(path.join(ROOT, 'app/scan.tsx')).default);
  assert.doesNotMatch(text(screen()), /allow/i);
  await quiet();
  env.asked = [];
  env.camera = { granted: true };
  await button(screen(), 'Continue').onPress();
  assert.deepEqual([env.asked, env.settings], [['camera'], undefined]);
  assert.ok(nodes(screen()).some(n => n.type === 'CameraView'));
});

test('camera refused: the button opens the Settings, and the camera is there when the user comes back', async () => {
  await phone();
  env.camera = { granted: false, canAskAgain: false };
  const screen = mount(require(path.join(ROOT, 'app/scan.tsx')).default);
  screen();
  await quiet();
  await button(screen(), 'Open Settings').onPress();
  assert.deepEqual([env.asked, env.settings], [[], true]);
  for (const state of ['background', 'active']) env.app.forEach(fn => fn(state)); // back, and nothing was changed
  await quiet();
  assert.ok(button(screen(), 'Open Settings'));
  env.camera = { granted: true, canAskAgain: true };
  env.app.forEach(fn => fn('active'));
  await quiet();
  assert.ok(nodes(screen()).some(n => n.type === 'CameraView'));
});

test('a picture from the library: the picker opens, nothing is asked', async () => {
  const p = await phone();
  assert.equal(await p.lib('photo').pickPhoto('library'), 'file:///picked.jpg');
  assert.deepEqual(env.asked, []);
});

for (const signedIn of [true, false]) {
  test(`Reveal me, ${signedIn ? '' : 'not '}signed in: the page says what the owner gets`, async () => {
    await phone({ signedIn });
    env.params = { slug: 'abc', name: 'Ada' };
    const screen = mount(require(path.join(ROOT, 'app/scan/save.tsx')).default);
    const row = nodes(screen()).filter(n => n.type === 'View' && nodes(n).some(k => k.type === 'Switch') && /Reveal me/.test(text(n))).pop();
    for (const what of [/your name and e-mail address/, /when you scanned/, /the place and the event if they are shown above/, /this scan only/, /Earlier scans stay/]) assert.match(text(row), what);
    assert.equal(/once you sign in/.test(text(row)), !signedIn);
    // Not sent yet: then to delete it is enough, also without a connection.
    assert.match(text(row), signedIn ? /delete this contact while you are online and signed in\./ : /delete this contact\./);
  });
}

test('Reveal me: not offered for a code without a card of ours, whose owner would never hear of it', async () => {
  await phone({ signedIn: true });
  env.params = { slug: '', name: 'Third Party' };
  const screen = mount(require(path.join(ROOT, 'app/scan/save.tsx')).default);
  assert.doesNotMatch(text(screen()), /Reveal me/);
});

const NEW_SCAN = { targetSlug: 'other', cardSnapshot: { name: 'Third Party' }, notes: '', tags: [], scannedAt: '2026-01-01T00:00:00Z' };
/** A time as the server writes it: no zeros at the end of the fraction. */
const asGo = t => new Date(t).toISOString().replace(/\.?0+Z$/, 'Z');
/** The scans of one or more accounts on a server: `scans` is id -> [account, what was sent].
 *  `lose`: it stores a scan, the answer never arrives. `refuse`: its answer to a deletion.
 *  `way` and `hold`: what a request waits for before it arrives, and before it is answered. */
function scanServer() {
  let last = 0, time = 0;
  const s = { online: true, scans: new Map(), way: undefined, hold: undefined, refuse: undefined, lose: false };
  s.server = async c => {
    if (!s.online) unreachable();
    if (c.url.endsWith('/v1/auth/apple')) return { body: { token: s.account, user: { id: s.account } } };
    if (c.url.endsWith('/v1/cards')) return { body: [] };
    if (!c.url.includes('/v1/scans')) return { body: {} };
    const account = c.headers.Authorization === 'Bearer tok' ? 'u1' : c.headers.Authorization?.slice(7);
    const id = c.url.split('/v1/scans/')[1];
    await s.way?.(c);
    if (c.method === 'DELETE' && s.refuse) return { status: s.refuse };
    const now = new Date(time = Math.max(Date.now(), time + 1)).toISOString(); // never the same twice
    if (c.method === 'POST') s.scans.set(`r${++last}`, [account, { ...c.body, createdAt: now, updatedAt: now }]);
    const mine = s.scans.get(id)?.[0] === account;
    const seen = c.headers['If-Match'];
    if (c.method === 'PATCH' && mine && seen && seen !== `"${s.scans.get(id)[1].updatedAt}"`) return { status: 412 };
    if (c.method === 'PATCH' && mine) Object.assign(s.scans.get(id)[1], { placeName: undefined, eventName: undefined, updatedAt: now }, c.body);
    const answer = c.method === 'POST' ? { status: 201, body: { ...c.body, id: `r${last}`, createdAt: now, updatedAt: now } }
      : c.method === 'GET' ? { body: [...s.scans].filter(([, [a]]) => a === account).map(([k, [, b]]) => ({ id: k, ...b, scannedAt: asGo(b.scannedAt) })) }
        : c.method === 'PATCH' ? { status: mine ? 200 : 404, body: { ...c.body, id, updatedAt: now } }
          : { status: mine && s.scans.delete(id) ? 204 : 404 };
    await s.hold?.(c);
    if (c.method === 'POST' && s.lose) unreachable();
    return answer;
  };
  return s;
}
const openTab = async name => { const screen = mount(require(path.join(ROOT, `app/(tabs)/${name}.tsx`)).default); screen(); await quiet(); return screen; };

/** What the Scanned tab shows for each scan: the name first. */
const rows = screen => {
  const { data, renderItem } = nodes(screen()).find(n => n.type === 'FlatList').props;
  return data.map(item => nodes(renderItem({ item })).filter(n => n.type === 'Text').map(text));
};
const names = screen => rows(screen).map(([name]) => name);
const known = screen => names(screen).filter(n => n.startsWith('Name of')).length;
const person = slug => ({ name: `Name of ${slug}`, title: 'Engineer', company: 'Engines', phones: ['1', '2'], emails: ['a@b.example'], photoUrl: `${CDN}/p/${slug}` });
const many = n => Array.from({ length: n }, (_, i) => `n${i}`);
/** `scanServer` with cards: `card` answers for each code, `asked` are the codes. `far`: scans of the other phone. */
function cardServer() {
  const s = scanServer(), at = '2026-02-01T00:00:00Z';
  const w = { s, asked: [], card: slug => ({ body: { ...person(slug), slug } }) };
  w.server = c => {
    const slug = c.url.split('/v1/c/')[1];
    if (slug === undefined) return s.server(c);
    w.asked.push(slug);
    return w.card(slug);
  };
  w.far = (...slugs) => slugs.forEach(targetSlug =>
    s.scans.set(`far-${targetSlug}`, ['u1', { targetSlug, notes: '', tags: [], scannedAt: at, createdAt: at, updatedAt: at }]));
  return w;
}

test('scans of the other phone and one made without a connection get their cards, once', async () => {
  const w = cardServer(), { card } = w;
  const p = await phone({ signedIn: true, server: w.server });
  w.far('gone', ...many(20));
  w.card = unreachable;
  const offline = (await scanCode('https://web.test/c/near')).name;
  const made = [['near', offline], ['near', offline], ['near', 'As scanned'], ['blank', ''], ['', '']];
  for (const [i, [targetSlug, name]] of made.entries()) {
    await p.lib('scans').createScan({ ...NEW_SCAN, targetSlug, cardSnapshot: { name }, scannedAt: `2026-01-01T00:00:0${i}Z` });
  }
  assert.equal(known(await openTab('scanned')), 0);
  w.asked = [];
  w.card = slug => (slug === 'gone' ? { status: 404 } : card(slug));
  const screen = await openTab('scanned');
  await comes('the names', () => known(screen) === 23);
  assert.deepEqual(names(screen).filter(n => !n.startsWith('Name of')).sort(), ['(unknown)', '(unknown)', 'As scanned']);
  assert.deepEqual(w.asked.sort(), ['blank', 'gone', 'near', ...many(20)].sort());
  const near = (await p.lib('scans').listScans()).filter(s => s.targetSlug === 'near').map(s => s.cardSnapshot);
  assert.deepEqual(near, [{ name: 'As scanned' }, person('near'), person('near')]);
  w.asked = [];
  await openTab('scanned');
  assert.deepEqual(w.asked, ['gone']); // the others are kept
  assert.deepEqual(p.calls('PATCH'), []); // a name is no edit
});

test('the names of a long list come eight at a time, and the rest is not asked for when the tab is left', async () => {
  const w = cardServer(), { card } = w, answers = [];
  const p = await phone({ signedIn: true, server: w.server });
  w.far(...many(30));
  w.card = slug => new Promise(r => { answers.push(() => r(card(slug))); });
  const answer = () => answers.splice(0).forEach(a => a());
  const kept = async () => (await p.lib('scans').listScans()).filter(s => s.cardSnapshot).length;
  const screen = await openTab('scanned');
  assert.deepEqual([names(screen).length, known(screen), answers.length], [30, 0, 8]);
  answer();
  await comes('the second round', () => answers.length === 8);
  assert.deepEqual([known(screen), await kept()], [8, 8]);
  env.blur();
  answer();
  await quiet();
  assert.deepEqual([known(screen), await kept(), w.asked.length], [8, 16, 16]);
});

for (const status of [undefined, 429, 500, 503]) {
  test(`cards answered with ${status ?? 'nothing'}: the Scanned tab does not try them all`, async () => {
    const w = cardServer();
    await phone({ signedIn: true, server: w.server });
    w.far(...many(30));
    w.card = status ? () => ({ status }) : unreachable;
    await openTab('scanned');
    assert.equal(w.asked.length, 8);
  });
}

for (const slow of [0, 5]) {
  test(`notes written and a scan deleted ${slow ? 'when the cards come' : 'while the cards are on their way'}: both stand`, async () => {
    const w = cardServer(), { card } = w;
    const p = await phone({ signedIn: true, server: w.server });
    w.far('a', 'b', 'c');
    let go;
    const wait = new Promise(r => { go = r; });
    w.card = slug => wait.then(() => card(slug));
    const screen = await openTab('scanned');
    const { listScans, updateScan, deleteScan } = p.lib('scans');
    const [a, b] = await Promise.all(['a', 'b'].map(async slug => (await listScans()).find(s => s.targetSlug === slug)));
    env.slow = slow;
    if (slow) go();
    await Promise.all([updateScan(a.id, { notes: 'mine', tags: ['t'] }, a), deleteScan(b.id)]);
    go();
    await comes('the names', () => known(screen) === 2);
    env.slow = 0;
    const now = await listScans();
    assert.deepEqual(now.map(s => [s.targetSlug, s.notes, s.cardSnapshot.name]).sort(), [['a', 'mine', 'Name of a'], ['c', '', 'Name of c']]);
    assert.deepEqual([...w.s.scans.keys()], ['far-a', 'far-c']);
    assert.equal(p.calls('PATCH').length, 1);
  });
}

for (const status of [200, 503]) {
  test(`the phone cannot read its scans when the cards come (${status}): the scans stay`, async () => {
    const w = cardServer(), { card } = w;
    const scan = slug => ({ id: slug, targetSlug: slug, notes: 'mine', tags: [], scannedAt: '2026-01-01T00:00:00Z' });
    const p = await phone({ scans: [scan('a'), scan('b')], server: w.server });
    let go;
    const wait = new Promise(r => { go = r; });
    w.card = slug => wait.then(() => (status === 200 ? card(slug) : { status }));
    await openTab('scanned');
    env.unreadable = ['dynolabs.scans.v1'];
    go();
    await quiet();
    env.unreadable = undefined;
    restart();
    assert.deepEqual((await p.lib('scans').listScans()).map(s => s.notes), ['mine', 'mine']);
  });
}

// ── A storage that iOS cannot read ───────────────────────────────────

const STORED = {
  cards: [CARD, { ...CARD, id: 'c2', slug: 'two' }, { ...CARD, id: 'c3', slug: undefined }],
  scans: [['s1', 'r1'], ['s2', undefined]].map(([id, serverId]) =>
    ({ id, serverId, account: 'u1', targetSlug: id, notes: 'mine', tags: [], scannedAt: '2026-01-01T00:00:00Z', createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' })),
};
const CARDS = 'cards.v1', SCANS = 'dynolabs.scans.v1', DELETED = 'dynolabs.scans.deleted.v1', LEFT = 'dynolabs.scans.leftBy';
const RESTART = 'Please restart the app';
/** Signed in as u1, after another account; a deletion of a third one waits; the server has one more scan. */
async function reader(list) {
  const s = scanServer(), at = '2026-02-01T00:00:00Z';
  s.scans.set('r9', ['u1', { targetSlug: 'far', notes: '', tags: [], scannedAt: at, createdAt: at, updatedAt: at }]);
  const p = await phone({ ...STORED, signedIn: true, server: s.server });
  env.storage.set(DELETED, JSON.stringify([{ serverId: 'r7', account: 'u2' }]));
  if (list !== DELETED) env.storage.set(LEFT, 'u0'); // else the scans are taken over before that list is read
  const was = new Map(env.storage);
  env.unreadable = [list];
  return { p, was };
}
const api = p => p.lib('api').api;

for (const [what, list, run] of [
  ['a card is saved', CARDS, p => p.lib('storage').saveCard({ ...CARD, id: 'c4' })],
  ['a card is changed', CARDS, p => p.lib('storage').changeCard('c2', c => ({ ...c, name: 'x' }))],
  ['a card is deleted', CARDS, p => p.lib('storage').deleteCard('c2')],
  ['a scan is made', SCANS, p => p.lib('scans').createScan(NEW_SCAN)],
  ['a scan is changed', SCANS, p => p.lib('scans').updateScan('s2', { notes: 'x' })],
  ['a scan is deleted', SCANS, p => p.lib('scans').deleteScan('s1')],
  ['a scan is deleted', DELETED, p => p.lib('scans').deleteScan('s1')],
  ['the Cards tab opens', CARDS, () => openTab('index')],
  ['the Scanned tab opens', SCANS, () => openTab('scanned')],
  ['the Scanned tab opens', DELETED, () => openTab('scanned')],
  ['the Scanned tab opens', LEFT, () => openTab('scanned')],
  ['the server is asked', 'device.id', p => api(p).listCards()],
  ['a small thing is stored', CARDS, async p => { await p.lib('storage').listCards(); await p.lib('scans').scansLeftBy('u1'); }],
]) {
  test(`iOS cannot read ${list} when ${what}, twice: all of it is there after a restart`, async () => {
    const { p, was } = await reader(list);
    for (let i = 0; i < 2; i++) await run(p).catch(() => {});
    await quiet();
    assert.equal(env.alerts.filter(a => a.title === RESTART).length, 1);
    env.unreadable = undefined;
    restart();
    assert.deepEqual(env.storage, was);
    assert.equal((await p.lib('storage').listCards()).length, 3);
  });
}

test('something is stored at the moment when iOS cannot read the cards: it does not get ahead', async () => {
  const { p, was } = await reader(CARDS);
  env.slow = 5;
  await Promise.allSettled([p.lib('storage').listCards(), p.lib('scans').scansLeftBy('u1')]);
  env.slow = 0;
  assert.deepEqual(env.storage, was);
});

for (const [title, press] of [
  ['Save failed', async page => { nodes(page()).find(n => n.type === 'TextInput').props.onChangeText('new'); await button(page(), 'Save').onPress(); }],
  ['Delete failed', async page => { button(page(), 'Delete contact').onPress(); await env.alerts.pop().buttons.at(-1).onPress(); }],
]) {
  test(`${title}: the page of a contact stays open and says so`, async () => {
    await phone({ ...STORED, server: scanServer().server });
    env.params = { id: 's2' };
    const page = mount(require(path.join(ROOT, 'app/scan/[id].tsx')).default);
    page();
    await quiet();
    env.unreadable = [SCANS];
    await press(page);
    assert.deepEqual([env.alerts.map(a => a.title), env.left], [[RESTART, title], false]);
  });
}

test('a change is asked for when iOS cannot read the list: it fails, and is not taken for "nothing to change"', async () => {
  const { p } = await reader(CARDS);
  await assert.rejects(p.lib('storage').changeCard('c2', c => ({ ...c, name: 'x' })), /open it again/);
  await assert.rejects(p.lib('scans').updateScan('s2', { notes: 'x' }), /open it again/);
});

test('a card is edited when iOS cannot read the cards: the server hears nothing, and the user is told', async () => {
  const p = await phone({ cards: [CARD], server: patched });
  await p.lib('device').getDeviceId(); // else nothing can be sent anyway
  const form = await edit('c1');
  env.unreadable = [CARDS];
  await rename(form, 'Ada', 'Eve');
  assert.deepEqual([p.calls('PATCH'), env.alerts.map(a => a.title), env.left], [[], [RESTART, 'Could not save card'], false]);
});

for (const how of ['Apple', 'LinkedIn']) {
  test(`signing in with ${how} when iOS cannot read the cards: it fails, and nobody is signed in`, async () => {
    const p = await phone({ ...STORED, server: accountServer({ online: true, card: CARD }) });
    env.unreadable = [CARDS];
    const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
    screen();
    await quiet();
    await signInButton(screen(), how).onPress();
    assert.match(env.alerts.at(-1).title, /sign in failed/i);
    assert.match(env.alerts.at(-1).text, /open it again/);
    assert.deepEqual([p.signedIn(), env.keychain.size, env.calls.filter(c => c.url.endsWith('/claim'))], [false, 0, []]);
  });
}

const MARK = 'dynolabs.session.deletion';
const accountTab = async () => {
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
  screen();
  await quiet();
  return { signOut: () => button(screen(), 'Sign out').onPress(), remove: async () => { button(screen(), 'Delete account').onPress(); await answer('Delete account'); } };
};
/** What the server does with DELETE is up to the test; afterwards it refuses the session if `refuses`, or cannot be reached. */
const deletionServer = (onDelete, after = {}) => c => {
  if (after.offline) unreachable();
  if (after.refuses && c.headers.Authorization) return { status: 401 };
  if (c.method === 'DELETE' && c.url.endsWith('/v1/users/me')) return onDelete();
  return { status: c.method === 'GET' ? 200 : 201, body: c.method === 'GET' ? [] : { ...CARD, id: 'new', slug: 'new' } };
};
const nothingSent = p => assert.deepEqual([...p.calls('POST'), ...p.calls('PUT'), ...p.calls('PATCH')], []);

for (const list of [CARDS, SCANS, DELETED]) {
  test(`the account is deleted, then iOS cannot read ${list}: the phone is empty at the latest after the next start, also without a connection`, async () => {
    const after = {};
    const p = await phone({ ...STORED, signedIn: true, server: deletionServer(() => { env.unreadable = [list]; after.refuses = true; return { status: 204 }; }, after) });
    env.storage.set(DELETED, JSON.stringify([{ serverId: 'r7', account: 'u2' }]));
    const tab = await accountTab();
    await tab.remove();
    if (list !== SCANS) { // those are removed without a look at them
      assert.deepEqual(env.alerts.slice(-2).map(a => a.title), [RESTART, 'Account deleted']);
      assert.match(env.alerts.at(-1).text, /open it again/);
      const told = env.alerts.length;
      await tab.signOut(); // it must not end here: the next start has to go on
      assert.deepEqual([env.alerts.length, p.signedIn()], [told + 1, true]);
      assert.match(env.alerts.at(-1).text, /could not all be removed.*open it again/);
      env.unreadable = undefined;
      after.offline = true;
      restart();
      await p.lib('auth').bootAuth();
      assert.match(env.alerts.at(-1).text, /gone from this phone too/);
    }
    assert.equal(p.signedIn(), false);
    after.offline = false;
    await openTab('index');
    await openTab('scanned');
    assert.deepEqual([p.cards(), await p.lib('scans').listScans(), env.keychain.size], [[], [], 0]);
    assert.deepEqual(JSON.parse(env.storage.get(DELETED)), [{ serverId: 'r7', account: 'u2' }]);
    nothingSent(p);
  });
}

for (const [how, days] of [['the next start', 90], ['signing out', 90], ['signing out after a start on the full phone', 90], ['a refused session in its last day', 0.5], ['"Delete account" once more', 90]]) {
  test(`the account is deleted while the phone is full, then there is space: ${how} clears the phone`, async () => {
    const after = {};
    const p = await phone({ ...STORED, signedIn: session(days), server: deletionServer(() => { env.full = true; return { status: 204 }; }, after) });
    let tab = await accountTab();
    await tab.remove();
    assert.match(env.alerts.at(-1).text, /could not all be removed.*free some space.*open it again/);
    const told = env.alerts.length;
    await tab.signOut();
    assert.deepEqual([env.alerts.length, p.signedIn()], [told + 1, true]);
    assert.match(env.alerts.at(-1).text, /could not all be removed/);
    if (how.endsWith('full phone')) {
      restart();
      await p.lib('auth').bootAuth();
      assert.match(env.alerts.at(-1).text, /could not all be removed/);
      tab = await accountTab();
    }
    env.full = false;
    after.offline = !how.startsWith('a refused');
    after.refuses = true;
    if (how === 'the next start') { restart(); await p.lib('auth').bootAuth(); }
    else if (how.startsWith('signing out')) await tab.signOut();
    else if (how.startsWith('a refused')) await p.lib('api').api.listCards().catch(() => {});
    else await tab.remove();
    assert.deepEqual([p.signedIn(), p.cards(), await p.lib('scans').listScans(), env.keychain.size], [false, [], [], 0]);
    if (!how.startsWith('"Delete')) assert.match(env.alerts.at(-1).text, /now gone from this phone too/);
    assert.equal(p.calls('DELETE').length, 1);
  });
}

/** u1 asks to delete the account; afterwards u2 can sign in, with either way. */
const nextPerson = onDelete => {
  let deleted = false;
  return c => {
    if (deleted && c.headers.Authorization === 'Bearer tok') return { status: 401 };
    if (c.method === 'DELETE' && c.url.endsWith('/v1/users/me')) { deleted = true; onDelete(); return { status: 204 }; }
    if (/\/v1\/auth\/(apple|linkedin)$/.test(c.url)) return { body: { token: 'tok2', user: { id: 'u2' } } };
    if (c.url.includes('/oauth/linkedin/') || c.url.endsWith('/claim')) return accountServer({ online: true, card: {} })(c);
    return { status: c.method === 'GET' ? 200 : 201, body: [] };
  };
};
const MINE = { ...CARD, id: 'mine', slug: 'mine', userId: 'u2' };

test('the app is ended after any step of the clearing: the next start finishes it, and the next person to sign in keeps the cards', async () => {
  let n = 0;
  for (let whole = false; !whole; n++) {
    const p = await phone({ ...STORED, signedIn: true, server: nextPerson(() => { env.steps = n; }) });
    void p.lib('auth').deleteAccount();
    for (let i = 0; i < 4; i++) await quiet();
    whole = env.steps > 0;
    env.steps = undefined;
    restart();
    await p.lib('auth').bootAuth();
    await openTab('index');
    await openTab('scanned');
    assert.deepEqual([p.signedIn(), p.cards(), await p.lib('scans').listScans()], [false, [], []], `ended after step ${n}`);
    nothingSent(p);
    await p.lib('storage').saveCard({ ...MINE });
    await p.lib('auth').signInWithApple();
    restart();
    await p.lib('auth').bootAuth();
    await openTab('index');
    assert.deepEqual([p.signedIn(), p.cards().map(c => c.id)], [true, ['mine']], `ended after step ${n}, then u2`);
  }
  assert.ok(n > 15, `only ${n} steps`);
});

for (const signIn of ['signInWithApple', 'signInWithLinkedIn']) {
  for (const [mark, stuck] of [['1', false], ['gone u1', false], ['gone u1', true]]) {
    test(`the mark "${mark}" of an earlier deletion stayed behind${stuck ? ' and iOS does not remove it' : ''}, then ${signIn}: the cards stay, also when that session is refused`, async () => {
      let refuses = false;
      const s = nextPerson(() => {});
      const p = await phone({ cards: [MINE], server: c => (refuses && c.headers.Authorization ? { status: 401 } : s(c)) });
      env.keychain.set(MARK, mark);
      if (stuck) env.stuck = MARK;
      await p.lib('auth')[signIn]();
      assert.equal(env.keychain.has(MARK), stuck);
      refuses = true;
      restart();
      await p.lib('auth').bootAuth();
      await openTab('index');
      assert.deepEqual([p.signedIn(), p.cards().map(c => c.id), env.alerts], [false, ['mine'], []]);
    });
  }
}

test('signing out after a restart with an open deletion, and only then iOS cannot read the cards: still signed in', async () => {
  const after = { offline: true };
  const p = await phone({ ...STORED, signedIn: true, server: deletionServer(() => ({}), after) });
  env.keychain.set(MARK, '1');
  restart();
  await p.lib('auth').bootAuth();
  env.unreadable = [CARDS];
  await (await accountTab()).signOut();
  assert.deepEqual([env.alerts.at(-1).title, p.signedIn()], ['Sign out failed', true]);
});

for (const [when, list, status] of [['before', CARDS], ['before', SCANS], ['before', 'device.id'], ['when the session is refused', SCANS, 401]]) {
  test(`"Delete account", and iOS cannot read ${list} ${when}: not deleted, and the next start does not take it for deleted`, async () => {
    const after = {};
    const p = await phone({ ...STORED, signedIn: true, server: deletionServer(() => { env.unreadable = [list]; return { status }; }, after) });
    if (!status) env.unreadable = [list];
    await (await accountTab()).remove();
    const told = env.alerts.map(a => a.title).filter(title => title !== 'Delete account?');
    assert.deepEqual([told, p.calls('DELETE').length], [[RESTART, 'Account not deleted'], status ? 1 : 0]);
    assert.match(env.alerts.at(-1).text, /open it again.*try again/);
    assert.equal(env.keychain.has(MARK), false);
    env.unreadable = undefined;
    after.refuses = true; // as after a change of the server's key: the account is still there
    restart();
    await p.lib('auth').bootAuth();
    await openTab('index');
    await openTab('scanned');
    assert.deepEqual([p.signedIn(), p.cards().length, (await p.lib('scans').listScans()).length], [false, 3, 2]);
    assert.ok(!env.alerts.some(a => a.title === 'Account deleted'));
  });
}

test('sign-out after a deletion without an answer, and iOS cannot read the cards: told, still signed in, the unsent card is not sent later', async () => {
  const after = {};
  const p = await phone({ ...STORED, signedIn: true, server: deletionServer(() => { env.unreadable = [CARDS]; unreachable(); }, after) });
  const tab = await accountTab();
  await tab.remove();
  assert.equal(env.alerts.at(-1).title, 'Deletion not confirmed');
  await tab.signOut();
  assert.deepEqual([env.alerts.at(-1).title, p.signedIn()], ['Sign out failed', true]);
  env.unreadable = undefined;
  after.offline = true;
  restart();
  await p.lib('auth').bootAuth();
  await p.lib('auth').signOut();
  after.offline = false;
  await openTab('index');
  nothingSent(p);
});

test('sign-out when iOS cannot read the scans: told, and still signed in, or the next account would send them', async () => {
  const { p, was } = await reader(SCANS);
  await (await accountTab()).signOut();
  assert.deepEqual([env.alerts.map(a => a.title), p.signedIn()], [[RESTART, 'Sign out failed'], true]);
  assert.deepEqual(env.storage, was);
});

test('a card is deleted when iOS cannot read the cards: the server hears nothing, and the user is told', async () => {
  const p = await phone({ cards: [CARD], server: refuses(204) });
  await p.lib('device').getDeviceId(); // else nothing can be sent anyway
  const form = await edit('c1');
  env.unreadable = [CARDS];
  button(form(), 'Delete card').onPress();
  await answer('Delete');
  assert.deepEqual([p.calls('DELETE'), env.alerts.slice(-2).map(a => a.title), env.left], [[], [RESTART, 'Could not delete card'], false]);
});

test('what iOS could not read is reported, with the reason it gave', async () => {
  const { p } = await reader(CARDS);
  await p.lib('storage').listCards();
  await quiet();
  assert.match(env.logged, /storage-read.*unreadable/);
});

test('iOS cannot read one key: nothing is read, stored or removed any more, until the app is started again', async () => {
  const { p, was } = await reader(CARDS);
  const { disk } = p.lib('disk');
  for (const run of [() => disk.getItem(CARDS), () => disk.getItem(SCANS), () => disk.setItem('x', '1'), () => disk.removeItem(LEFT)]) await assert.rejects(run(), /open it again/);
  assert.deepEqual(env.storage, was);
  env.unreadable = undefined;
  restart();
  assert.equal(await p.lib('disk').disk.getItem(CARDS), was.get(CARDS));
});

test('the phone is full: that card is not saved, and once there is space again the next one is', async () => {
  const p = await phone({ cards: [CARD] });
  env.full = true;
  await assert.rejects(p.lib('storage').saveCard({ ...CARD, id: 'c2' }), /no space left/);
  env.full = false;
  await p.lib('storage').saveCard({ ...CARD, id: 'c3' });
  assert.deepEqual([p.cards().map(c => c.id), env.alerts], [['c1', 'c3'], []]);
});

test('only lib/disk.ts talks to the storage of the phone', () => {
  const files = ['lib', 'app', 'components'].flatMap(d => fs.readdirSync(path.join(ROOT, d), { recursive: true }).map(f => path.join(d, f)));
  const users = files.filter(f => /\.tsx?$/.test(f) && fs.readFileSync(path.join(ROOT, f), 'utf8').includes("from '@react-native-async-storage/"));
  assert.deepEqual(users, [path.join('lib', 'disk.ts')]);
});

test('the banner for the iPhone contacts does not wait for the names', async () => {
  const w = cardServer();
  await phone({ signedIn: true, server: w.server });
  w.far('a');
  w.card = slug => (slug === 'abc' ? { body: LIVE } : new Promise(() => {}));
  env.contacts = [contact()];
  const screen = await openTab('scanned');
  assert.ok(nodes(screen()).some(n => n.type === 'Pressable' && /need updating/.test(text(n))));
});

test('names stored by the visit before are shown, also if the connection has gone', async () => {
  const w = cardServer(), { card } = w;
  await phone({ signedIn: true, server: w.server });
  w.far('a');
  let go;
  w.card = slug => new Promise(r => { go = () => r(card(slug)); });
  await openTab('scanned');
  env.blur();
  let fail;
  w.card = () => new Promise((_, no) => { fail = () => no(new TypeError('Network request failed')); });
  const screen = await openTab('scanned');
  go();
  await quiet();
  fail();
  await quiet();
  assert.equal(known(screen), 1);
});

for (const online of [true, false]) {
  test(`a scan ${online ? 'with' : 'without'} a connection: ${online ? 'may' : 'may not'} go to the iPhone contacts, the page asks by name`, async () => {
    const w = cardServer(), { card } = w;
    const p = await phone({ signedIn: true, server: w.server });
    if (!online) w.card = unreachable;
    env.params = await scanCode('https://web.test/c/near');
    const save = mount(require(path.join(ROOT, 'app/scan/save.tsx')).default);
    save();
    await quiet();
    const toggle = nodes(save()).filter(n => n.type === 'Switch')[0].props;
    assert.equal(!!toggle.disabled, !online);
    assert.ok(nodes(save()).some(n => n.type === 'Text' && text(n) === `Reveal me to ${online ? 'Name of near' : 'this contact'}`));
    if (online) toggle.onValueChange(true);
    await button(save(), 'Save').onPress();
    assert.deepEqual(env.contacts.map(c => c.name), online ? ['Name of near'] : []);
    w.card = card;
    env.params = { id: (await p.lib('scans').listScans())[0].id };
    const page = mount(require(path.join(ROOT, 'app/scan/[id].tsx')).default);
    page();
    await quiet();
    button(page(), 'Delete contact').onPress();
    assert.match(env.alerts.at(-1).text, /^Remove Name of near from/);
  });
}

test('a contact that is no card of ours is never sent', async () => {
  const p = await phone({ signedIn: true, server: scanServer().server });
  await p.lib('scans').createScan({ ...NEW_SCAN, targetSlug: '' });
  await openTab('scanned');
  assert.deepEqual(p.calls('POST'), []);
  assert.equal((await p.lib('scans').listScans()).length, 1);
});

for (const reveal of [true, false]) {
  test(`scan without a connection, reveal ${reveal}: sent later, as it was`, async () => {
    const s = scanServer();
    const p = await phone({ signedIn: true, server: s.server });
    s.online = false;
    await p.lib('scans').createScan({ ...NEW_SCAN, reveal });
    s.online = true;
    await openTab('scanned');
    await openTab('scanned');
    assert.deepEqual([...s.scans.values()].map(([, b]) => b.reveal), [reveal]);
  });
}

for (const [made, account, reveal] of [['in the account u1', 'u1', true], ['in the account u1', 'u2', false], ['signed out', 'u2', true]]) {
  test(`"Reveal me" on a scan made ${made}, then ${account} signs in: name shown ${reveal}`, async () => {
    const s = scanServer();
    const p = await phone({ signedIn: made !== 'signed out', server: s.server });
    s.online = false;
    await p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
    await p.lib('auth').signOut();
    s.online = true;
    s.account = account;
    await p.lib('auth').signInWithApple();
    assert.deepEqual([...s.scans.values()].map(([a, b]) => [a, b.reveal]), [[account, reveal]]);
  });
}

for (const tab of ['scanned', 'index']) {
  test(`scan deleted without a connection: gone on the server when the tab "${tab}" opens after a restart`, async () => {
    const s = scanServer();
    const p = await phone({ signedIn: true, server: s.server });
    const { id } = await p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
    s.online = false;
    await p.lib('scans').deleteScan(id);
    assert.equal(s.scans.size, 1);
    s.online = true;
    restart();
    const opened = openTab(tab); // the tab is there before the root layout has booted
    if (tab === 'scanned') await opened;
    await p.lib('auth').bootAuth();
    await opened;
    if (tab === 'scanned') await openTab(tab);
    await quiet();
    assert.equal(s.scans.size, 0);
    assert.deepEqual(await p.lib('scans').listScans(), []);
    const before = p.calls('DELETE').length;
    await openTab('scanned');
    assert.equal(p.calls('DELETE').length, before);
  });
}

test('scan deleted after signing out: gone on the server when that account signs in, another one does not end it', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  const { id } = await p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
  await p.lib('auth').signOut();
  await p.lib('scans').deleteScan(id);
  for (const account of ['u2', 'u1']) {
    assert.equal(s.scans.size, 1);
    s.account = account;
    await p.lib('auth').signInWithApple();
    if (account === 'u2') await p.lib('auth').signOut();
  }
  assert.equal(s.scans.size, 0);
  assert.deepEqual(await p.lib('scans').listScans(), []);
});

test('scan of an older version, unsent and revealed: after a plain sign-out it does not go out under the next name', async () => {
  const s = scanServer();
  s.online = false;
  const p = await phone({ signedIn: true, scans: [{ ...NEW_SCAN, id: 's1', reveal: true }], server: s.server });
  await p.lib('auth').signOut();
  s.online = true;
  s.account = 'u2';
  await p.lib('auth').signInWithApple();
  assert.deepEqual([...s.scans.values()].map(([a, b]) => [a, b.reveal]), [['u2', false]]);
});

for (const how of ['a plain sign-out', 'a refused session']) {
  test(`scan made after ${how}, signed out, with "Reveal me": the name of the next account is shown`, async () => {
    const s = scanServer();
    const p = await phone({ signedIn: true, server: c => (c.headers.Authorization === 'Bearer tok' ? { status: 401 } : s.server(c)) });
    if (how === 'a plain sign-out') await p.lib('auth').signOut();
    else await p.lib('api').api.scansInbox().catch(() => {});
    assert.equal(p.signedIn(), false);
    await p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
    s.account = 'u2';
    await p.lib('auth').signInWithApple();
    assert.deepEqual([...s.scans.values()].map(([a, b]) => [a, b.reveal]), [['u2', true]]);
  });
}

for (const status of [500, 401, 403]) {
  test(`deletion of a scan answered with ${status}: it is repeated until the server has done it`, async () => {
    const s = scanServer();
    const p = await phone({ signedIn: true, server: s.server });
    const { id } = await p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
    s.refuse = status;
    await p.lib('scans').deleteScan(id);
    assert.equal(p.signedIn(), status !== 401);
    assert.equal(s.scans.size, 1);
    s.refuse = undefined;
    s.account = 'u1';
    if (status === 401) await p.lib('auth').signInWithApple();
    await openTab('index');
    assert.equal(s.scans.size, 0);
  });
}

test('another account deletes itself on this phone: the waiting deletion of the first one is still done', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  const { id } = await p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
  await p.lib('auth').signOut();
  await p.lib('scans').deleteScan(id);
  s.account = 'u2';
  await p.lib('auth').signInWithApple();
  await p.lib('auth').deleteAccount();
  assert.equal(s.scans.size, 1);
  s.account = 'u1';
  await p.lib('auth').signInWithApple();
  assert.equal(s.scans.size, 0);
});

/** A revealed scan at 12 hundredths of a second that the server has and this phone does not know of, another one
 *  of the same card two seconds later, and one of another card in the same second. */
async function lostAnswer() {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  s.lose = true;
  const { id } = await p.lib('scans').createScan({ ...NEW_SCAN, scannedAt: '2026-01-01T00:00:03.120Z', reveal: true });
  s.lose = false;
  const later = await p.lib('scans').createScan({ ...NEW_SCAN, scannedAt: '2026-01-01T00:00:05.120Z' });
  const other = await p.lib('scans').createScan({ ...NEW_SCAN, targetSlug: 'another', scannedAt: '2026-01-01T00:00:03.900Z' });
  assert.equal(s.scans.size, 3);
  const left = async () => [[...s.scans.values()].map(([a, b]) => `${a} ${b.targetSlug} ${b.scannedAt}`), (await p.lib('scans').listScans()).map(x => x.id).sort()];
  const gone = [['u1 other 2026-01-01T00:00:05.120Z', 'u1 another 2026-01-01T00:00:03.900Z'], [later.id, other.id].sort()];
  return { s, p, id, left, gone };
}

for (const tab of ['scanned', 'index']) {
  test(`the answer to a scan got lost, the scan is deleted, tab "${tab}": gone on the server, only this one, and not back`, async () => {
    const { p, id, left, gone } = await lostAnswer();
    await p.lib('scans').deleteScan(id);
    await openTab(tab);
    await openTab('scanned');
    assert.deepEqual(await left(), gone);
    const before = env.calls.length;
    await openTab('scanned');
    assert.equal(env.calls.length, before + 1); // the list alone: nothing waits any more
  });
}

test('the answer to a scan got lost, the scan is deleted without a connection: gone on the server after a restart', async () => {
  const { s, p, id, left, gone } = await lostAnswer();
  s.online = false;
  await p.lib('scans').deleteScan(id);
  restart();
  s.online = true;
  await p.lib('auth').bootAuth();
  await p.lib('scans').pullServerScans(); // the list alone does not bring it back
  assert.deepEqual((await left())[1], gone[1]);
  await openTab('index');
  assert.deepEqual(await left(), gone);
});

test('the answer to a scan got lost, the scan is deleted after signing out: gone when that account is back, another one does not end it', async () => {
  const { s, p, id, left, gone } = await lostAnswer();
  await p.lib('auth').signOut();
  await p.lib('scans').deleteScan(id);
  for (const account of ['u2', 'u1']) {
    s.account = account;
    await p.lib('auth').signInWithApple();
    if (account === 'u2') await p.lib('auth').signOut();
  }
  assert.deepEqual((await left())[0], gone[0]);
});

test('the answer to a scan got lost: it is not sent twice, later notes arrive, and deleting it leaves nothing', async () => {
  const { s, p, id, left, gone } = await lostAnswer();
  await p.lib('scans').updateScan(id, { notes: 'Met at the fair' });
  await openTab('scanned');
  await openTab('index');
  assert.deepEqual([...s.scans.values()].map(([, b]) => [b.notes, b.reveal ?? false]), [['Met at the fair', true], ['', false], ['', false]]);
  assert.equal((await p.lib('scans').listScans()).length, 3);
  await p.lib('scans').deleteScan(id);
  assert.deepEqual(await left(), gone);
});

for (const edited of [false, true]) {
  test(`the answer to a scan got lost, then notes on another phone, ${edited ? 'and here' : 'none here'}: the ${edited ? 'ones from here, with the tag and the place from there,' : 'other ones'} stay`, async () => {
    const { s, p, id } = await lostAnswer();
    const theirs = { notes: 'Call on Monday', tags: ['fair'], placeName: 'London', eventName: 'Fair' };
    Object.assign(s.scans.get('r1')[1], theirs);
    await new Promise(r => { setTimeout(r, 2); }); // nobody edits within a millisecond
    if (edited) await p.lib('scans').updateScan(id, { notes: 'Met at the fair', tags: [] });
    await openTab('scanned');
    const wanted = edited ? { ...theirs, notes: 'Met at the fair' } : theirs;
    const { serverId, ...here } = await p.lib('scans').getScan(id);
    assert.equal(serverId, 'r1');
    for (const [k, v] of Object.entries(wanted)) assert.deepEqual([k, here[k], s.scans.get('r1')[1][k]], [k, v, v]);
  });
}

/** Signs in, and later the session is refused. */
async function visit(p, s, account) {
  s.account = account;
  await p.lib('auth').signInWithApple();
  s.gone = true;
  await p.lib('api').api.scansInbox().catch(() => {});
  s.gone = false;
  assert.equal(p.signedIn(), false);
}

test('scan from the server, edited there before and after, another account in between: this phone does not put its old copy back', async () => {
  const s = scanServer();
  const p = await phone({ server: c => (s.gone ? { status: 401 } : s.server(c)) });
  const there = { ...NEW_SCAN, notes: 'First', createdAt: '2026-01-01T00:00:01Z', updatedAt: '2026-01-01T00:00:02Z' };
  s.scans.set('r9', ['u1', there]);
  await visit(p, s, 'u1');
  there.notes = 'Second';
  await visit(p, s, 'u2');
  await visit(p, s, 'u1');
  assert.equal(there.notes, 'Second');
  assert.deepEqual((await p.lib('scans').listScans()).map(x => x.notes), ['Second']);
});

test('the session is refused right after the scans were sent: the next account gets all of them, none is taken for one it has', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, scans: [{ ...SCAN, serverId: 'r9', scannedAt: NEW_SCAN.scannedAt }, { ...NEW_SCAN, id: 's2', targetSlug: 'new' }],
    server: c => (s.gone ? { status: 401 } : s.server(c)) });
  s.scans.set('r9', ['u1', { ...NEW_SCAN }]);
  await p.lib('scans').pushLocalScans(); // asks for the list of u1
  s.gone = true;
  await p.lib('api').api.scansInbox().catch(() => {});
  s.gone = false;
  s.account = 'u2';
  await p.lib('auth').signInWithApple();
  assert.deepEqual([...s.scans.values()].filter(([a]) => a === 'u2').map(([, b]) => b.targetSlug).sort(), ['new', 'other']);
});

test('a scan with "Reveal me" that u2 could not send either: it does not go out under the name of u2 the next time', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  s.way = c => { if (c.method === 'POST') unreachable(); };
  await p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
  s.account = 'u2';
  for (const works of [false, true]) {
    await p.lib('auth').signOut();
    if (works) s.way = undefined;
    await p.lib('auth').signInWithApple();
  }
  assert.deepEqual([...s.scans.values()].map(([a, b]) => [a, b.reveal]), [['u2', false]]);
});

for (const [where, wait] of [['already there', 'hold'], ['still on its way', 'way']]) {
  test(`scan deleted while it is being sent, ${where}, and its answer gets lost: gone on the server too`, async () => {
    const s = scanServer();
    const p = await phone({ signedIn: true, server: s.server });
    let go;
    s[wait] = c => c.method === 'POST' && new Promise(r => { go = r; });
    s.lose = true;
    const saved = p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
    await quiet();
    await p.lib('scans').deleteScan((await p.lib('scans').listScans())[0].id);
    go();
    await saved;
    await openTab('index');
    assert.equal(s.scans.size, 0);
    assert.deepEqual(await p.lib('scans').listScans(), []);
  });
}

test('many scans made without a connection: the server is asked once for what it has', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  s.online = false;
  for (const n of [1, 2, 3]) await p.lib('scans').createScan({ ...NEW_SCAN, targetSlug: `card${n}` });
  s.online = true;
  env.calls = [];
  await p.lib('scans').pushLocalScans();
  assert.deepEqual([p.calls('GET').length, p.calls('POST').length], [1, 3]);
});

test('scan made and deleted while nobody is signed in: nothing of it stays on the phone', async () => {
  const p = await phone();
  const { id } = await p.lib('scans').createScan(NEW_SCAN);
  await p.lib('scans').deleteScan(id);
  assert.doesNotMatch(JSON.stringify([...env.storage]), /other/);
});

test('scan deleted while it is being sent: neither here nor on the server', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  let go;
  s.hold = c => c.method === 'POST' && new Promise(r => { go = r; });
  const saved = p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
  await quiet();
  await p.lib('scans').deleteScan((await p.lib('scans').listScans())[0].id);
  go();
  await saved;
  assert.equal(s.scans.size, 0);
  assert.deepEqual(await p.lib('scans').listScans(), []);
});

test('scan deleted while the list is on its way: it does not come back', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  const { id } = await p.lib('scans').createScan(NEW_SCAN);
  let go;
  s.hold = c => c.method === 'GET' && new Promise(r => { go = r; });
  const pull = p.lib('scans').pullServerScans();
  await quiet();
  await p.lib('scans').deleteScan(id);
  go();
  await pull;
  assert.deepEqual(await p.lib('scans').listScans(), []);
});

test('two screens send the same scan at the same time: it is there once, also when the list was faster', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  s.online = false;
  await p.lib('scans').createScan(NEW_SCAN);
  s.online = true;
  const answers = [];
  s.hold = c => c.method === 'POST' && new Promise(r => { answers.push(r); });
  const pushes = [p.lib('scans').pushLocalScans(), p.lib('scans').pushLocalScans()];
  await quiet();
  await p.lib('scans').pullServerScans();
  for (const go of answers) go();
  await Promise.all(pushes);
  assert.equal(s.scans.size, 1);
  assert.equal((await p.lib('scans').listScans()).length, 1);
});

/** A scan that this phone has sent. `note` changes its notes here, `there` is the server's copy, `r1`. */
async function sentScan() {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: c => (s.gone ? { status: 401 } : s.server(c)) });
  const scans = () => p.lib('scans'); // after a restart it is another one
  const { id } = await scans().createScan({ ...NEW_SCAN, reveal: true });
  env.calls = [];
  return {
    s, p, id, scans,
    note: notes => scans().updateScan(id, { notes }),
    here: async () => (await scans().getScan(id)).notes,
    there: () => s.scans.get('r1')[1],
    /** The session is refused. */
    refuse: async () => { s.gone = true; await p.lib('api').api.scansInbox().catch(() => {}); s.gone = false; },
    /** What went to the server: the notes, and the session. */
    patches: () => p.calls('PATCH').map(c => `${c.body.notes} ${c.headers.Authorization.slice(7)}`),
  };
}

for (const tab of ['index', 'scanned']) {
  test(`notes changed without a connection: on the server when the tab "${tab}" opens after a restart, once`, async () => {
    const { s, p, id, scans, there } = await sentScan();
    s.online = false;
    await scans().updateScan(id, { notes: 'Met at the fair', tags: ['fair'] });
    restart();
    s.online = true;
    env.calls = [];
    await p.lib('auth').bootAuth();
    await openTab(tab);
    await openTab(tab);
    assert.deepEqual([there().notes, there().tags, there().reveal], ['Met at the fair', ['fair'], true]);
    assert.equal(p.calls('PATCH').length, 1);
  });
}

for (const lost of [false, true]) {
  test(`notes changed again while the first change is on its way${lost ? ', then the connection is gone' : ''}: one after the other, the last ones stay`, async () => {
    const { s, note, here, there, patches } = await sentScan();
    let go;
    s.way = c => (c.method === 'PATCH' ? new Promise(r => { go = r; }) : undefined);
    const saved = [note('One')];
    await quiet();
    saved.push(note('Two'));
    await quiet();
    assert.deepEqual(patches(), ['One tok']);
    s.way = lost ? unreachable : undefined;
    go();
    await Promise.all(saved);
    s.way = undefined;
    await openTab('index');
    assert.deepEqual([await here(), there().notes], ['Two', 'Two']);
    assert.deepEqual(patches(), ['One tok', 'Two tok']);
  });
}

test('notes changed while the scan itself is on its way: they follow it', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  let go;
  s.way = c => c.method === 'POST' && new Promise(r => { go = r; });
  const saved = p.lib('scans').createScan(NEW_SCAN);
  await quiet();
  const [{ id }] = await p.lib('scans').listScans();
  await p.lib('scans').updateScan(id, { notes: 'Met at the fair' });
  go();
  await saved;
  assert.deepEqual([...s.scans.values()].map(([, b]) => b.notes), ['Met at the fair']);
});

test('notes changed on a scan that was deleted on another phone: asked once, the text stays here, the scan does not come back there', async () => {
  const { s, p, note, here, patches } = await sentScan();
  s.scans.clear();
  await note('Mine');
  for (const tab of ['index', 'scanned', 'index']) await openTab(tab);
  assert.deepEqual([patches(), p.calls('POST'), s.scans.size, await here()], [['Mine tok'], [], 0, 'Mine']);
  await note('Mine again');
  await openTab('scanned');
  assert.deepEqual([patches().length, await here()], [1, 'Mine again']);
});

test('notes changed after signing out: they wait for the account that has the scan', async () => {
  const { s, p, note, there, patches } = await sentScan();
  await p.lib('auth').signOut();
  await note('Mine');
  s.account = 'u2';
  await p.lib('auth').signInWithApple();
  await note('Mine too');
  await openTab('index');
  assert.deepEqual([patches(), there().notes], [[], '']);
  await p.lib('auth').signOut();
  s.account = 'u1';
  await p.lib('auth').signInWithApple();
  assert.deepEqual([patches(), there().notes], [['Mine too u1'], 'Mine too']);
});

for (const when of ['before', 'while']) {
  test(`the session is refused, another account signs in, notes changed without a connection ${when} it was there: both accounts get them`, async () => {
    const { s, p, note, here, there, refuse } = await sentScan();
    await pause(2); // nobody edits within a millisecond
    if (when === 'before') { s.online = false; await note('Mine'); s.online = true; }
    await refuse();
    s.account = 'u2';
    await p.lib('auth').signInWithApple();
    if (when === 'while') await note('Mine');
    await visit(p, s, 'u2');
    s.account = 'u1';
    await p.lib('auth').signInWithApple();
    assert.deepEqual([await here(), there().notes, s.scans.get('r2')], ['Mine', 'Mine', ['u2', { ...s.scans.get('r2')[1], notes: 'Mine', reveal: false }]]);
    assert.equal(s.scans.size, 2);
  });
}

test('notes that never went out, another account in between that cannot send them either: they still go to the first one', async () => {
  const { s, p, note, here, there, refuse } = await sentScan();
  s.online = false;
  await note('Mine');
  s.online = true;
  Object.assign(there(), { notes: 'Theirs', updatedAt: '2099-01-01T00:00:00Z' });
  await refuse();
  s.way = c => { if (c.method === 'POST') unreachable(); };
  await visit(p, s, 'u2');
  s.way = undefined;
  s.account = 'u1';
  await p.lib('auth').signInWithApple();
  assert.deepEqual([await here(), there().notes, s.scans.size], ['Mine', 'Mine', 1]);
});

for (const open of [false, true]) {
  test(`notes changed on another phone${open ? ', and here without a connection: the ones from here stay, on both, with the tags and the place from there' : ': they come here'}`, async () => {
    const { s, id, scans, note, there } = await sentScan();
    s.online = false;
    if (open) await note('Mine');
    s.online = true;
    Object.assign(there(), { notes: 'Theirs', tags: ['fair'], placeName: 'London', eventName: 'Fair', updatedAt: '2099-01-01T00:00:00Z' });
    await openTab('scanned');
    const { notes, tags, placeName, eventName } = await scans().getScan(id);
    assert.deepEqual([notes, tags, placeName, eventName], [open ? 'Mine' : 'Theirs', ['fair'], 'London', 'Fair']);
    assert.equal(there().notes, notes);
    Object.assign(there(), { notes: undefined, tags: [], placeName: undefined, eventName: undefined }); // emptied there
    await openTab('scanned');
    assert.deepEqual(await scans().getScan(id).then(x => [x.notes, x.tags, x.placeName]), ['', [], undefined]);
  });
}

const MAY = minute => `2026-05-20T10:${minute}:00.000Z`;
const LATER = { updatedAt: '2099-01-01T00:00:00Z' };
for (const tab of ['index', 'scanned']) {
  for (const [what, before, here, there, notes, tags] of [
    ['a tag is added here, notes are written there', {}, { tags: ['fair'] }, { notes: 'Theirs' }, 'Theirs', ['fair']],
    ['notes are written here, a tag is added there', {}, { notes: 'Mine' }, { tags: ['fair'] }, 'Mine', ['fair']],
    ['one tag is added here, another one there', { tags: ['old'] }, { tags: ['old', 'here'] }, { tags: ['old', 'there'] }, '', ['old', 'there', 'here']],
    ['a tag is removed here, another one is added there', { tags: ['old'] }, { tags: [] }, { tags: ['old', 'there'] }, '', ['there']],
    ['a tag is added here, another one is removed there', { tags: ['old'] }, { tags: ['old', 'here'] }, { tags: [] }, '', ['here']],
    ['a part of the notes is removed here, a tag is added there', { notes: 'Long text' }, { notes: 'Long' }, { tags: ['fair'] }, 'Long', ['fair']],
    ['the notes are removed here, a tag is added there', { notes: 'Old' }, { notes: '' }, { tags: ['fair'] }, '', ['fair']],
  ]) {
    test(`two phones, this one without a connection, then the tab "${tab}": ${what}: both changes stay`, async () => {
      const { s, id, scans, there: row } = await sentScan();
      await scans().updateScan(id, before);
      s.online = false;
      await scans().updateScan(id, here);
      s.online = true;
      Object.assign(row(), there, LATER);
      await openTab(tab);
      const mine = await scans().getScan(id);
      assert.deepEqual([[mine.notes, mine.tags], [row().notes, row().tags]], [[notes, tags], [notes, tags]]);
    });
  }
}

test('a tag is added before the first list of this version, notes were written on another phone: both stay', async () => {
  const s = scanServer();
  s.scans.set('r9', ['u1', { ...NEW_SCAN, notes: 'Theirs', createdAt: MAY(10), updatedAt: MAY(30) }]);
  const p = await phone({ signedIn: true, scans: [{ ...NEW_SCAN, notes: 'Old', id: 's1', serverId: 'r9', createdAt: MAY(10), updatedAt: MAY(10) }], server: s.server });
  s.online = false;
  await p.lib('scans').updateScan('s1', { tags: ['fair'] });
  s.online = true;
  await openTab('index');
  assert.deepEqual([s.scans.get('r9')[1].notes, s.scans.get('r9')[1].tags], ['Theirs', ['fair']]);
});

test('the answer to a change got lost, and another phone has written more behind it: that stays', async () => {
  const { s, note, here, there } = await sentScan();
  s.hold = c => { if (c.method === 'PATCH') unreachable(); };
  await note('First half');
  s.hold = undefined;
  assert.equal(there().notes, 'First half');
  Object.assign(there(), { notes: 'First half, second half' }, LATER);
  await openTab('index');
  await openTab('scanned');
  assert.deepEqual([await here(), there().notes], ['First half, second half', 'First half, second half']);
});

for (const [more, tab] of [[0], [1], [99], [0, 'index'], [1, 'scanned']]) {
  test(`another phone changes the scan between the list and our change${tab ? `, sent by the tab "${tab}"` : ''}, ${more + 1} times: ${more < 5 ? 'both changes stay' : 'given up for now, ours waits'}`, async () => {
    const { s, p, scans, id, here, there } = await sentScan();
    s.online = !tab;
    if (tab) await scans().updateScan(id, { notes: 'Mine' });
    s.online = true;
    env.calls = [];
    let n = 0;
    s.hold = c => { if (c.method === 'GET' && n <= more) Object.assign(there(), { tags: [`t${++n}`], updatedAt: `2099-01-01T00:00:${String(n).padStart(2, '0')}Z` }); };
    await (tab ? openTab(tab) : scans().updateScan(id, { notes: 'Mine' }));
    assert.equal(there().notes ?? '', more < 5 ? 'Mine' : '');
    if (!tab) assert.equal(p.calls('PATCH').length, more < 5 ? more + 2 : 5);
    s.hold = undefined;
    await openTab('index');
    const { tags } = await scans().getScan(id);
    assert.deepEqual([await here(), there().notes, tags, there().tags], ['Mine', 'Mine', [`t${n}`], [`t${n}`]]);
  });
}

/** The scan here and on the server: notes and tags. */
const bothSides = async (p, s, id, serverId = 'r1') => {
  const mine = await p.lib('scans').getScan(id), [, there] = s.scans.get(serverId);
  return [[mine.notes, mine.tags], [there.notes ?? '', there.tags]];
};
const twice = (notes, tags) => [[notes, tags], [notes, tags]];

// The version of May 2026 kept the server's updatedAt, which has microseconds, with a scan it got from there.
const PG = minute => `2026-05-20T10:${minute}:00.123456Z`;
for (const [what, here, there, want] of [
  ['the other phone has removed a tag', { notes: 'Text', tags: ['fair', 'todo'] }, { notes: 'Text', tags: ['fair'] }, ['Text', ['fair']]],
  ['the other phone has deleted the notes', { notes: 'Secret' }, { notes: '', tags: [] }, ['', []]],
  ['the other phone has written on, a tag is added here before the first list', { notes: 'Old', tag: 'fair' }, { notes: 'New text', tags: [] }, ['New text', ['fair']]],
  ['it was edited here, and that did not arrive', { notes: 'Mine', tags: ['mine'], updatedAt: MAY(40) }, { notes: '', tags: [] }, ['Mine', ['mine']]],
]) {
  test(`scan that an older version got from the server: ${what}`, async () => {
    const s = scanServer(), { tag, ...mine } = here;
    s.scans.set('r9', ['u1', { ...NEW_SCAN, ...there, createdAt: PG(10), updatedAt: PG(30) }]);
    const p = await phone({ signedIn: true, scans: [{ ...NEW_SCAN, id: 's1', serverId: 'r9', createdAt: PG(10), updatedAt: PG(20), ...mine }], server: s.server });
    s.online = false;
    if (tag) await p.lib('scans').updateScan('s1', { tags: [tag] });
    s.online = true;
    await openTab('index');
    await openTab('scanned');
    assert.deepEqual(await bothSides(p, s, 's1', 'r9'), twice(...want));
  });
}

test('older version, nobody else has changed the scan: notes deleted and a tag removed without a connection stay so', async () => {
  const s = scanServer();
  s.scans.set('r9', ['u1', { ...NEW_SCAN, notes: 'Secret', tags: ['wrong', 'fair'], createdAt: PG(10), updatedAt: PG(10) }]);
  const p = await phone({ signedIn: true, scans: [{ ...NEW_SCAN, tags: ['fair'], id: 's1', serverId: 'r9', createdAt: MAY(10), updatedAt: MAY(20) }], server: s.server });
  await openTab('index');
  assert.deepEqual(await bothSides(p, s, 's1', 'r9'), twice('', ['fair']));
});

const lostChange = async (t, patch) => {
  t.s.hold = c => { if (c.method === 'PATCH') unreachable(); };
  await t.scans().updateScan(t.id, patch);
  t.s.hold = undefined;
};
for (const [what, before, wrong, back] of [
  ['a tag is added and removed again', {}, { tags: ['wrong'] }, { tags: [] }],
  ['a tag is removed and added again', { tags: ['fair'] }, { tags: [] }, { tags: ['fair'] }],
  ['notes are written and deleted again', {}, { notes: 'Secret' }, { notes: '' }],
  ['notes are deleted and written again', { notes: 'Good text' }, { notes: '' }, { notes: 'Good text' }],
]) {
  for (const how of ['the answer gets lost', 'the app is closed before the answer', 'the second change is faster than the answer']) {
    test(`one phone, ${what}, ${how}: the last change counts`, async () => {
      const t = await sentScan(), { s, p, id, scans } = t;
      await scans().updateScan(id, before);
      if (how === 'the answer gets lost') {
        await lostChange(t, wrong);
        await scans().updateScan(id, back);
        assert.deepEqual(await bothSides(p, s, id), twice(back.notes ?? '', back.tags ?? [])); // at once
      } else {
        let go;
        s.hold = c => c.method === 'PATCH' && !go && new Promise(r => { go = r; });
        const saved = scans().updateScan(id, wrong);
        await comes('the change', () => go);
        if (how === 'the app is closed before the answer') {
          s.online = false;
          restart();
          await p.lib('auth').bootAuth();
          await scans().updateScan(id, back);
          s.online = true;
        } else {
          await scans().updateScan(id, back);
          await scans().pullServerScans();
          go();
          await saved;
        }
      }
      await openTab('index');
      await openTab('scanned');
      assert.deepEqual(await bothSides(p, s, id), twice(back.notes ?? '', back.tags ?? []));
      const sent = p.calls('PATCH').length;
      await openTab('index');
      assert.equal(p.calls('PATCH').length, sent);
    });
  }
}

for (const [what, patch, theirs, want] of [
  ['writes on: that stays', { notes: 'Call him' }, { notes: 'Called, wants an offer' }, ['Called, wants an offer', []]],
  // Here it looks the same if the tag has never arrived.
  ['removes the tag: in doubt it stays', { tags: ['todo'] }, { tags: [] }, ['', ['todo']]],
]) {
  test(`a change arrives, its answer gets lost, the other phone sees it and ${what}`, async () => {
    const t = await sentScan();
    await lostChange(t, patch);
    Object.assign(t.there(), theirs, LATER);
    await openTab('index');
    await openTab('scanned');
    assert.deepEqual(await bothSides(t.p, t.s, t.id), twice(...want));
    if (what.startsWith('writes on')) assert.equal(t.p.calls('PATCH').length, 1); // what came from there does not go back
  });
}

test('notes arrive, the answer gets lost, another account signs in that has the scan with notes of its own: it has not seen ours, they stay', async () => {
  const t = await sentScan(), { s, p, id, scans, refuse } = t;
  const signIn = async account => { s.account = account; await p.lib('auth').signInWithApple(); };
  await refuse();
  await visit(p, s, 'u2'); // it has the scan now
  await signIn('u1');
  await lostChange(t, { notes: 'Mine' });
  await refuse();
  Object.assign(s.scans.get('r2')[1], { notes: 'Theirs' }, LATER);
  await signIn('u2');
  await openTab('index');
  assert.deepEqual([(await scans().getScan(id)).notes, s.scans.get('r2')[1].notes, s.scans.size], ['Mine', 'Mine', 2]);
});

for (const arrives of [false, true]) {
  const lost = async (t, patch) => {
    t.s[arrives ? 'hold' : 'way'] = c => { if (c.method === 'PATCH') unreachable(); };
    await t.scans().updateScan(t.id, patch);
    t.s.hold = t.s.way = undefined;
  };
  const how = arrives ? 'arrives, its answer gets lost' : 'does not arrive';
  for (const wrong of ['Met at the fairr', '']) {
    test(`notes are ${wrong ? 'changed' : 'deleted'}, that ${how}, they are put back, the other phone has written new ones: those stay`, async () => {
      const t = await sentScan();
      await t.note('Met at the fair');
      await lost(t, { notes: wrong });
      t.s.online = false;
      await t.note('Met at the fair');
      t.s.online = true;
      Object.assign(t.there(), { notes: 'Wants an offer' }, LATER);
      await openTab('index');
      await openTab('scanned');
      assert.deepEqual(await bothSides(t.p, t.s, t.id), twice('Wants an offer', []));
    });
  }
  test(`notes are changed, that ${how}, the other phone has deleted them: the text stays`, async () => {
    const t = await sentScan();
    await t.note('Old');
    await lost(t, { notes: 'New' });
    Object.assign(t.there(), { notes: '' }, LATER);
    await openTab('index');
    assert.deepEqual(await bothSides(t.p, t.s, t.id), twice('New', []));
  });
  test(`a tag is removed, that ${how}: removed on both with the next opening`, async () => {
    const t = await sentScan();
    await t.scans().updateScan(t.id, { tags: ['wrong'] });
    await lost(t, { tags: [] });
    await openTab('index');
    assert.deepEqual(await bothSides(t.p, t.s, t.id), twice('', []));
  });
}

test('a tag is added, that does not arrive, the other phone adds one and removes one: all three count', async () => {
  const { s, p, id, scans, there } = await sentScan();
  await scans().updateScan(id, { tags: ['old'] });
  s.way = c => { if (c.method === 'PATCH') unreachable(); };
  await scans().updateScan(id, { tags: ['old', 'mine'] });
  s.way = undefined;
  Object.assign(there(), { tags: ['theirs'] }, LATER);
  await openTab('index');
  assert.deepEqual(await bothSides(p, s, id), twice('', ['theirs', 'mine']));
});

test('notes do not arrive, other ones arrive without an answer, then the first ones again: the last change counts', async () => {
  const t = await sentScan();
  t.s.way = c => { if (c.method === 'PATCH') unreachable(); };
  await t.note('One');
  t.s.way = undefined;
  await lostChange(t, { notes: 'Two' });
  await t.note('One');
  assert.deepEqual(await bothSides(t.p, t.s, t.id), twice('One', []));
});

for (const status of [400, 401, 412, 500]) {
  const [notes, why] = status === 500 ? ['Theirs', 'it may have arrived, theirs stay'] : ['Mine', 'it has not arrived, ours stay'];
  test(`the server answers changed notes with ${status}, then notes are written on another phone: ${why}`, async () => {
    const { s, p, id, note, there } = await sentScan();
    const { server } = s;
    s.server = c => (c.method === 'PATCH' ? { status } : server(c));
    await note('Mine');
    s.server = server;
    assert.equal(p.calls('PATCH').length, status === 412 ? 5 : 1);
    Object.assign(there(), { notes: 'Theirs' }, LATER);
    s.account = 'u1';
    if (status === 401) await p.lib('auth').signInWithApple();
    await openTab('index');
    await openTab('scanned');
    assert.deepEqual(await bothSides(p, s, id), twice(notes, []));
  });
}

test('scan made and edited without a connection, it arrives, its answer gets lost, the other phone writes on: that stays', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  s.online = false;
  const { id } = await p.lib('scans').createScan(NEW_SCAN);
  s.online = true;
  s.way = c => { if (c.method === 'POST') unreachable(); };
  await openTab('index'); // the first try does not arrive
  s.way = undefined;
  s.online = false;
  await p.lib('scans').updateScan(id, { notes: 'First text', tags: ['todo'] });
  s.online = true;
  s.lose = true;
  await openTab('index');
  s.lose = false;
  Object.assign(s.scans.get('r1')[1], { notes: 'Better text', tags: [] }, LATER);
  await openTab('index');
  await openTab('scanned');
  assert.deepEqual(await bothSides(p, s, id), twice('Better text', []));
});

test('"Reveal me", and while the list is on its way somebody else signs in: the scan does not go out under that name', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  s.online = false;
  await p.lib('scans').createScan({ ...NEW_SCAN, reveal: true });
  s.online = true;
  let go;
  s.hold = c => c.method === 'GET' && !go && new Promise(r => { go = r; });
  const push = p.lib('scans').pushLocalScans();
  await comes('the list', () => go);
  await p.lib('auth').signOut();
  s.account = 'u2';
  const signedIn = p.lib('auth').signInWithApple();
  await quiet();
  go();
  await push;
  await signedIn;
  await openTab('index');
  assert.deepEqual([...s.scans.values()].map(([a, b]) => [a, b.reveal]), [['u2', false]]);
});

test('the scans of u1 are being sent, u2 signs in: the rest is not taken for scans that u2 has', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: c => s.server(c) });
  s.online = false;
  await p.lib('scans').createScan({ ...NEW_SCAN, targetSlug: 'one' });
  s.online = s.lose = true;
  await p.lib('scans').createScan(NEW_SCAN); // u1 has it now, this phone does not know
  s.lose = false;
  let go, claim;
  s.hold = c => c.method === 'POST' && !go && new Promise(r => { go = r; });
  const push = p.lib('scans').pushLocalScans();
  await comes('the first scan', () => go);
  await p.lib('auth').signOut();
  s.account = 'u2';
  const { server } = s;
  s.server = async c => { if (c.url.endsWith('/claim')) await new Promise(r => { claim = r; }); return server(c); };
  const signedIn = p.lib('auth').signInWithApple();
  await comes('the sign-in of u2', () => claim);
  go();
  await push;
  s.server = server;
  claim();
  await signedIn;
  await openTab('index');
  const mine = (await p.lib('scans').listScans()).filter(x => x.account === 'u2');
  assert.ok(mine.length);
  assert.deepEqual(mine.map(x => s.scans.get(x.serverId)[0]), mine.map(() => 'u2'));
});

test('notes changed, and while the list is on its way somebody else signs in: nothing is sent with that session', async () => {
  const { s, p, id, scans } = await sentScan();
  let go;
  s.hold = c => c.method === 'GET' && !go && new Promise(r => { go = r; });
  const saved = scans().updateScan(id, { notes: 'Mine' });
  await comes('the list', () => go);
  await p.lib('auth').signOut();
  s.account = 'u2';
  const signedIn = p.lib('auth').signInWithApple();
  await quiet();
  go();
  await saved;
  await signedIn;
  assert.deepEqual(p.calls('PATCH').filter(c => c.url.endsWith('/r1')), []);
});

test('one phone: a tag is on its way, a list from before comes, the answer gets lost, the tag is removed again: it does not come back', async () => {
  const { s, p, id, scans } = await sentScan();
  let go;
  s.way = c => c.method === 'PATCH' && new Promise(r => { go = r; });
  s.hold = c => { if (c.method === 'PATCH') unreachable(); };
  const saved = scans().updateScan(id, { tags: ['wrong'] });
  await comes('the change', () => go);
  await scans().pullServerScans();
  go();
  await saved;
  s.way = s.hold = undefined;
  s.online = false;
  await scans().updateScan(id, { tags: [] });
  s.online = true;
  await openTab('scanned');
  await openTab('index');
  assert.deepEqual(await bothSides(p, s, id), twice('', []));
});

test('notes written on two phones, the ones from the other phone hold the ones from here: nothing is lost, theirs stay', async () => {
  const { s, p, id, note, there } = await sentScan();
  s.online = false;
  await note('Met at the fair');
  s.online = true;
  Object.assign(there(), { notes: 'Met at the fair, wants an offer' }, LATER);
  await openTab('index');
  assert.deepEqual(await bothSides(p, s, id), twice('Met at the fair, wants an offer', []));
});

test('the server has the tags in another order: that one counts, nothing is sent', async () => {
  const { s, p, id, scans, there } = await sentScan();
  await scans().updateScan(id, { tags: ['a', 'b'] });
  Object.assign(there(), { tags: ['b', 'a'] }, LATER);
  env.calls = [];
  await openTab('scanned');
  await openTab('index');
  assert.deepEqual([await bothSides(p, s, id), p.calls('PATCH')], [twice('', ['b', 'a']), []]);
});

test('an older list, from a second without a fraction: it does not take the notes back', async () => {
  const { s, p, id, scans, there } = await sentScan();
  Object.assign(there(), { notes: 'New', updatedAt: '2099-01-01T00:00:01.5Z' });
  await openTab('scanned');
  s.hold = undefined;
  const { server } = s;
  s.server = async c => { const a = await server(c); if (c.method === 'GET' && Array.isArray(a.body)) a.body = a.body.map(r => ({ ...r, notes: 'Old', updatedAt: '2099-01-01T00:00:01Z' })); return a; };
  await scans().pullServerScans();
  s.server = server;
  assert.deepEqual(await bothSides(p, s, id), twice('New', []));
});

test('the server refuses changed notes with 500: they are sent again when a tab opens', async () => {
  const { s, p, note, here, there } = await sentScan();
  const server = globalThis.fetch;
  globalThis.fetch = (url, init) => (init?.method === 'PATCH' ? Promise.resolve(new Response('{}', { status: 500 })) : server(url, init));
  await note('Mine');
  globalThis.fetch = server;
  assert.equal(there().notes, '');
  await openTab('index');
  assert.deepEqual([await here(), there().notes, p.calls('PATCH').length, s.scans.size], ['Mine', 'Mine', 1, 1]);
});

test('the answer to a scan got lost, notes are written while the server is asked for it: they stay, with the tags from there', async () => {
  const s = scanServer();
  const p = await phone({ signedIn: true, server: s.server });
  s.lose = true;
  await p.lib('scans').createScan(NEW_SCAN);
  s.lose = false;
  Object.assign(s.scans.get('r1')[1], { notes: 'Theirs', tags: ['fair'] }, LATER);
  const [{ id }] = await p.lib('scans').listScans();
  let go;
  s.hold = c => c.method === 'GET' && !go && new Promise(r => { go = r; });
  const push = p.lib('scans').pushLocalScans();
  await quiet();
  await p.lib('scans').updateScan(id, { notes: 'Mine' });
  go();
  await push;
  await openTab('scanned');
  assert.deepEqual([(await p.lib('scans').getScan(id)).notes, s.scans.get('r1')[1].notes, s.scans.get('r1')[1].tags, s.scans.size], ['Mine', 'Mine', ['fair'], 1]);
});

test('the clock of the server goes back: a change is sent once, and the next one too', async () => {
  const { s, note, here, there, patches } = await sentScan();
  Object.assign(there(), LATER);
  await openTab('scanned');
  await note('One');
  await openTab('scanned');
  await note('Two');
  await openTab('scanned');
  assert.deepEqual([await here(), there().notes, patches(), s.scans.size], ['Two', 'Two', ['One tok', 'Two tok'], 1]);
  Object.assign(there(), LATER);
  await openTab('scanned');
  Object.assign(there(), { tags: ['fair'], updatedAt: '2098-01-01T00:00:00Z' });
  await note('Three');
  assert.deepEqual([await here(), there().notes, there().tags], ['Three', 'Three', ['fair']]);
});

test('notes are changed and sent while the list is on its way: the older ones in the list do not come back', async () => {
  const { s, scans, note, here, there } = await sentScan();
  let go;
  s.hold = c => c.method === 'GET' && !go && new Promise(r => { go = r; });
  const pull = scans().pullServerScans();
  await quiet();
  await note('Mine');
  assert.equal(there().notes, 'Mine');
  go();
  await pull;
  assert.equal(await here(), 'Mine');
});

for (const [what, here, there, notes, sentTimes] of [ // minutes of creation and last change, notes
  ['never edited, but on another phone', [10, 10, 'Old'], [11, 30, 'Theirs'], 'Theirs', 0],
  ['edited, and it arrived', [10, 20, 'Mine'], [11, 21, 'Mine'], 'Mine', 0],
  ['edited before the scan was sent', [10, 20, 'Mine'], [31, 31, 'Mine'], 'Mine', 0],
  ['edited, and it did not arrive', [10, 20, 'Mine'], [11, 11, ''], 'Mine', 1],
  ['edited, and it did not arrive, the clock of the phone is slow', [10, 20, 'Mine'], [31, 31, 'Old'], 'Mine', 1],
  ['never edited, but emptied on another phone', [10, 10, 'Old'], [11, 30, ''], '', 0],
  ['edited later than on another phone, but it has no notes', [10, 40, ''], [11, 30, 'Theirs'], 'Theirs', 0],
  ['edited, later on another phone too', [10, 20, 'Mine'], [11, 30, 'Theirs'], 'Theirs', 0],
  ['edited after another phone, and it did not arrive', [10, 40, 'Mine'], [11, 30, 'Theirs'], 'Mine', 1],
  ['edited, and another old phone sent its empty notes later, with a tag', [10, 20, 'Mine'], [11, 30, ''], 'Mine', 1],
]) {
  test(`scan of an older version, ${what}: "${notes}" stays, sent ${sentTimes} times`, async () => {
    const s = scanServer();
    const stored = ([created, updated, text]) => ({ ...NEW_SCAN, notes: text, createdAt: MAY(created), updatedAt: MAY(updated) });
    s.scans.set('r9', ['u1', stored(there)]);
    const p = await phone({ signedIn: true, scans: [{ ...stored(here), id: 's1', serverId: 'r9', placeName: '' }], server: s.server });
    for (const tab of ['index', 'scanned', 'index', 'scanned']) await openTab(tab);
    assert.deepEqual([(await p.lib('scans').getScan('s1')).notes, s.scans.get('r9')[1].notes, p.calls('PATCH').length], [notes, notes, sentTimes]);
  });
}

for (const [what, minute] of [['earlier', 20], ['later', 40]]) {
  const tags = ['theirs', 'mine'];
  test(`scan of an older version with a tag, ${what} than another old phone gave it one: both tags stay`, async () => {
    const s = scanServer();
    s.scans.set('r9', ['u1', { ...NEW_SCAN, notes: 'Theirs', tags: ['theirs'], createdAt: MAY(10), updatedAt: MAY(30) }]);
    const p = await phone({ signedIn: true, scans: [{ ...NEW_SCAN, id: 's1', serverId: 'r9', tags: ['mine'], createdAt: MAY(10), updatedAt: MAY(minute) }], server: s.server });
    await openTab('scanned');
    const mine = await p.lib('scans').getScan('s1');
    assert.deepEqual([mine.notes, mine.tags, s.scans.get('r9')[1].notes, s.scans.get('r9')[1].tags], ['Theirs', tags, 'Theirs', tags]);
  });
}

test('notes changed without a connection, then another account signs in that has the scan with a tag of its own: both stay there', async () => {
  const { s, p, note, refuse } = await sentScan();
  const signIn = async account => { s.account = account; await p.lib('auth').signInWithApple(); };
  await refuse();
  await visit(p, s, 'u2'); // it has the scan now
  await signIn('u1');
  await note('One');
  s.online = false;
  await note('Mine');
  s.online = true;
  await refuse();
  s.scans.get('r2')[1].tags = ['theirs'];
  await signIn('u2');
  assert.deepEqual([s.scans.get('r2')[1].notes, s.scans.get('r2')[1].tags, s.scans.size], ['Mine', ['theirs'], 2]);
  assert.equal(p.calls('PATCH').filter(c => c.url.endsWith('/r2')).length, 1); // the version of the other account's copy is none here
});

test('scan of an older version, edited in an account that does not have it: the notes go to the one that has it', async () => {
  const s = scanServer();
  s.scans.set('r9', ['u2', { ...NEW_SCAN, createdAt: MAY(10), updatedAt: MAY(10) }]);
  const p = await phone({ signedIn: true, scans: [{ ...NEW_SCAN, id: 's1', serverId: 'r9', createdAt: MAY(10), updatedAt: MAY(10) }], server: s.server });
  await p.lib('scans').updateScan('s1', { notes: 'Mine' });
  await p.lib('auth').signOut();
  s.account = 'u2';
  await p.lib('auth').signInWithApple();
  await openTab('index');
  assert.deepEqual([(await p.lib('scans').getScan('s1')).notes, s.scans.get('r9')[1].notes], ['Mine', 'Mine']);
});

for (const [what, change, notes, sentNotes] of [
  ['nothing is changed', () => {}, 'Theirs', []],
  ['a tag is removed', form => button(form(), 'old').onPress(), 'Theirs', ['Theirs tok']],
  ['the notes are changed', form => input(form, 'First').onChangeText('Mine'), 'Mine', ['Mine tok']],
]) {
  test(`newer notes arrive while a scan is open, ${what}, Save: "${notes}" stays`, async () => {
    const { p, id, scans, here, there, patches } = await sentScan();
    await scans().updateScan(id, { notes: 'First', tags: ['old'] });
    env.calls = [];
    env.params = { id };
    const form = mount(require(path.join(ROOT, 'app/scan/[id].tsx')).default);
    form();
    await quiet();
    Object.assign(there(), { notes: 'Theirs' });
    await p.lib('scans').pullServerScans();
    change(form);
    await button(form(), 'Save').onPress();
    assert.deepEqual([await here(), there().notes, patches()], [notes, notes, sentNotes]);
  });
}

for (const [what, change, tags] of [
  ['another one is added', form => { nodes(form()).filter(n => n.type === 'TextInput')[1].props.onChangeText('here'); nodes(form()).filter(n => n.type === 'TextInput')[1].props.onSubmitEditing(); }, ['old', 'there', 'here']],
  ['the old one is removed', form => button(form(), 'old').onPress(), ['there']],
]) {
  test(`a tag arrives from another phone while a scan is open, ${what}, Save: all changes stay`, async () => {
    const { p, id, scans, there } = await sentScan();
    await scans().updateScan(id, { tags: ['old'] });
    env.params = { id };
    const form = mount(require(path.join(ROOT, 'app/scan/[id].tsx')).default);
    form();
    await quiet();
    Object.assign(there(), { tags: ['old', 'there'] });
    await p.lib('scans').pullServerScans();
    change(form);
    await button(form(), 'Save').onPress();
    assert.deepEqual([(await scans().getScan(id)).tags, there().tags], [tags, tags]);
  });
}

// ── iPhone Contacts ──────────────────────────────────────────────────

const LIVE = { ...CARD, name: 'Ada L', title: 'Engineer', company: 'Engines', phones: ['+44 20 5550100', '+44 20 5550199'], emails: ['Ada@example.com', 'ada@new.example'] };
const contact = () => ({
  id: 'k1', contactType: 'person', name: 'Ada', urlAddresses: [{ url: 'https://web.test/c/abc', label: 'profile' }],
  phoneNumbers: [{ id: '1', number: '07700 900123', label: 'home' }, { id: '2', number: '0044 (20) 555-0100', label: 'mobile' }],
  emails: [{ id: '3', email: 'ada@home.example', label: 'home' }, { id: '4', email: 'ada@example.com', label: 'work' }],
  jobTitle: 'My sister',
});

test('Sync adds to an iPhone contact and takes nothing away; then the banner is gone', async () => {
  await phone({ server: () => ({ body: LIVE }) });
  env.contacts = [contact()];
  let screen = await openTab('scanned');
  const banner = () => nodes(screen()).filter(n => n.type === 'Pressable' && /need updating/.test(text(n)))[0];
  await banner().props.onPress();
  const was = contact(), [now] = env.contacts;
  assert.deepEqual(now.phoneNumbers.map(p => [p.number, p.label]), [...was.phoneNumbers.map(p => [p.number, p.label]), ['+44 20 5550199', 'mobile']]);
  assert.deepEqual(now.emails.map(e => [e.email, e.label]), [...was.emails.map(e => [e.email, e.label]), ['ada@new.example', 'work']]);
  assert.equal(now.jobTitle, 'My sister');
  assert.equal(now.company, 'Engines');
  assert.deepEqual(Object.keys(env.contactWrites[0]).sort(), ['company', 'contactType', 'emails', 'id', 'phoneNumbers']);
  assert.equal(env.contactWrites[0].contactType, 'person');
  screen = await openTab('scanned');
  assert.equal(banner(), undefined);
});

// ── Inbox and error screen ───────────────────────────────────────────

/** The Inbox of somebody whose cards nobody has scanned with the app. `opened`: how often each was opened. */
const inbox = async opened => {
  const cards = [CARD, { ...CARD, id: 'c2', slug: 'abd' }, { ...DRAFT, id: 'local-1' }];
  await phone({ signedIn: true, cards, server: c => {
    if (c.url.endsWith('/v1/scans/inbox')) return { body: { totalScans: 0, last7Days: 0, last30Days: 0, uniqueUsers: 0 } };
    if (!c.url.includes('/v1/inbox/reach')) return { body: [] };
    const n = opened[new URL(c.url).searchParams.get('slug')];
    return n === undefined ? { status: 403 } : { body: { totals: { profile: n, vcf: 0, pkpass: 0 } } };
  } });
  const [screen, header] = [(await openTab('inbox'))()].flatMap(s => [s, nodes(s).find(n => n.type === 'FlatList')?.props.ListHeaderComponent]);
  return { empty: /No activity yet/.test(text(screen)), views: nodes(header).find(n => n.props.label === 'Profile views')?.props.value };
};

for (const [what, opened, seen] of [
  ['both cards were opened with the phone camera', { abc: 3, abd: 2 }, { empty: false, views: 5 }],
  ['the server refuses the numbers of one card', { abd: 2 }, { empty: false, views: 2 }],
  ['nobody has opened a card', { abc: 0, abd: 0 }, { empty: true, views: undefined }],
]) {
  test(`Inbox: ${what}`, async () => { assert.deepEqual(await inbox(opened), seen); });
}

const OLDER = { status: 404, body: '404 page not found' }; // a server that does not know the request
const saysNo = [['the server fails', refuses(500)], ['no connection', unreachable], ['an older server', () => OLDER]];

/** An Inbox with one person who was met twice, and three callback requests. `change` answers what is
 *  not a GET, and may take something out of `has`, what the server has; `prepare` changes that first. */
const fullInbox = async (change = () => ({ status: 204 }), prepare = () => {}) => {
  const has = {
    leads: ['Eve', 'Mia', 'Zoe'].map(n => ({ id: `lead-${n}`, fromName: n, fromEmail: `${n}@web.example`, message: 'Hi', createdAt: '2026-12-24T10:00:00Z' })),
    connections: ['s1', 's2'].map((id, i) => ({ id, userId: 'u2', name: 'Bob', email: 'bob@web.example', scannedAt: `2026-12-2${i}T10:00:00Z` })),
  };
  prepare(has);
  const p = await phone({ signedIn: true, server: c => {
    if (c.method !== 'GET') return change(c, has);
    if (c.url.endsWith('/v1/leads')) return has.slow?.() ?? { body: [...has.leads] };
    if (c.url.endsWith('/v1/scans/connections')) return { body: [...has.connections] };
    return { body: { totalScans: 2, last7Days: 2, last30Days: 2, uniqueUsers: 1 } };
  } });
  const screen = await openTab('inbox');
  const list = () => nodes(screen()).find(n => n.type === 'FlatList').props;
  const rows = () => [list().ListHeaderComponent, ...list().data.map(item => list().renderItem({ item }))];
  return {
    ...p, screen, rows, has,
    /** Whose rows can be seen. */
    names: () => rows().flatMap(nodes).flatMap(n => n.props.of ?? []).join(' '),
    /** Taps "..." of a row, and then these buttons, one in each question. */
    choose: async (of, ...labels) => {
      rows().flatMap(nodes).find(n => n.props.of === of).props.onPress();
      for (const label of labels) await answer(label);
    },
    said: () => env.alerts.at(-1).title,
    changes: () => env.calls.filter(c => c.method !== 'GET').map(c => [c.method, c.url.replace(API, ''), c.body]),
  };
};

for (const [what, who, taps, request, left, said] of [
  ['a person is blocked', 'Bob', ['Block', 'Block'], ['POST', '/v1/blocks', { userId: 'u2' }], 'Eve Mia Zoe', 'Block Bob?'],
  ['a request is deleted', 'Mia', ['Delete', 'Delete'], ['DELETE', '/v1/leads/lead-Mia', undefined], 'Bob Bob Eve Zoe', 'Delete this request?'],
  ['a request is reported', 'Mia', ['Report', 'Report'], ['POST', '/v1/reports', { kind: 'lead', id: 'lead-Mia' }], 'Bob Bob Eve Zoe', 'Reported'],
]) {
  test(`Inbox: ${what}: asked first, gone at once and for good`, async () => {
    let done;
    const i = await fullInbox((c, has) => new Promise(r => { done = () => {
      has.leads = has.leads.filter(l => left.includes(l.fromName));
      has.connections = has.connections.filter(() => left.includes('Bob'));
      r({ status: 204 });
    }; }));
    assert.equal(i.names(), 'Bob Bob Eve Mia Zoe');
    await i.choose(who, taps[0]);
    assert.deepEqual(i.changes(), []);
    assert.equal(env.alerts.at(-1).buttons[0].text, 'Cancel');
    const over = answer(taps[1]);
    await quiet();
    assert.equal(i.names(), left); // before the server has answered
    done();
    await over;
    await quiet();
    assert.equal(i.names(), left);
    assert.deepEqual(i.changes(), [request]);
    assert.equal(i.said(), said);
  });

  for (const [why, server] of saysNo) {
    test(`Inbox: ${what}, ${why}: the row is back at its place and the user is told`, async () => {
      const i = await fullInbox(server);
      await i.choose(who, ...taps);
      await quiet();
      assert.equal(i.names(), 'Bob Bob Eve Mia Zoe');
      assert.match(i.said(), /^Could not (block|delete|report)$/);
    });
  }

  test(`Inbox: ${what} that is not there any more: gone, no message`, async () => {
    const i = await fullInbox(refuses(404));
    i.has.leads = i.has.connections = [];
    await i.choose(who, ...taps);
    await quiet();
    assert.equal(i.names(), '');
    assert.doesNotMatch(i.said(), /Could not|Reported/);
  });
}

test('Inbox: a person is reported: the server gets the scan, the person stays, the user is thanked', async () => {
  const i = await fullInbox();
  await i.choose('Bob', 'Report', 'Report');
  await quiet();
  assert.deepEqual(i.changes(), [['POST', '/v1/reports', { kind: 'connection', id: 's1' }]]);
  assert.equal(i.said(), 'Reported');
  assert.equal(i.names(), 'Bob Bob Eve Mia Zoe');
});

for (const [why, server] of [...saysNo, ['taken back meanwhile', refuses(404)]]) {
  test(`Inbox: a person is reported, ${why}: the user is told`, async () => {
    const i = await fullInbox(server);
    await i.choose('Bob', 'Report', 'Report');
    await quiet();
    assert.equal(i.said(), 'Could not report');
  });
}

test('Inbox: an older list that arrives late does not bring a deleted request back', async () => {
  let late;
  const i = await fullInbox((c, has) => {
    has.leads = has.leads.filter(l => !c.url.endsWith(l.id));
    return { status: 204 };
  });
  i.has.slow = () => { const body = [...i.has.leads]; i.has.slow = undefined; return new Promise(r => { late = () => r({ body }); }); };
  const first = i.choose('Eve', 'Delete', 'Delete');
  await comes('the list after the first deletion', () => late);
  await i.choose('Mia', 'Delete', 'Delete');
  await quiet();
  late();
  await first;
  await quiet();
  assert.equal(i.names(), 'Bob Bob Zoe');
});

test('Inbox: what was deleted and blocked stays away, also when the list does not load afterwards', async () => {
  const i = await fullInbox((c, has) => { has.slow = () => ({ status: 500 }); return { status: 204 }; });
  await i.choose('Eve', 'Delete', 'Delete');
  await i.choose('Bob', 'Block', 'Block');
  assert.equal(i.names(), 'Mia Zoe');
});

test('Inbox: the session is over when something is deleted: the sign-in page', async () => {
  const i = await fullInbox(refuses(401));
  await i.choose('Eve', 'Delete', 'Delete');
  await quiet();
  assert.match(text(i.screen()), /Sign in to see your inbox/);
});

test('Inbox: VoiceOver finds "..." of every row, with the name, outside of what else can be tapped', async () => {
  const i = await fullInbox();
  for (const row of i.rows()) {
    for (const n of nodes(row).filter(n => n.type === 'Pressable')) assert.ok(!nodes(n.props.children).some(k => k.props.of));
  }
  const more = i.rows().flatMap(nodes).find(n => n.props.of === 'Mia');
  const { accessibilityLabel, accessibilityRole } = more.type(more.props).props;
  assert.deepEqual([accessibilityLabel, accessibilityRole], ['Options for Mia', 'button']);
});

/** The page of blocked people, reached from the Inbox. */
const blockedPage = async (blocks, change = () => ({ status: 204 })) => {
  const server = c => (c.method === 'GET' ? blocks : change(c));
  await phone({ signedIn: true, server: c => (c.url.endsWith('/v1/blocks') || c.method !== 'GET' ? server(c) : { body: [] }) });
  nodes((await openTab('inbox'))()).find(n => n.props.accessibilityLabel === 'Blocked people').props.onPress();
  const screen = mount(require(path.join(ROOT, `app${env.pushed}.tsx`)).default);
  screen();
  await quiet();
  const list = () => nodes(screen()).find(n => n.type === 'FlatList')?.props;
  return {
    screen, row: i => text(list().renderItem({ item: list().data[i] })), count: () => list().data.length, list,
    unblock: async i => { await button(list().renderItem({ item: list().data[i] }), 'Unblock').onPress(); await quiet(); },
  };
};
const BLOCKS = { body: { blocked: ['u2', 'u3'], people: [{ userId: 'u2', name: 'Bob', blockedAt: '2026-12-24T10:00:00Z' }, { userId: 'u3', blockedAt: '2026-12-23T10:00:00Z' }] } };

test('blocked people: names, and Unblock takes one off the list', async () => {
  const page = await blockedPage(BLOCKS);
  assert.match(page.row(0), /^BobBlocked on .*2026/);
  assert.match(page.row(1), /^\(unknown\)Blocked on/);
  await page.unblock(0);
  assert.deepEqual(env.calls.filter(c => c.method === 'DELETE').map(c => c.url), [`${API}/v1/blocks/u2`]);
  assert.equal(page.count(), 1);
  assert.deepEqual(env.alerts, []);
});

for (const [why, server] of saysNo) {
  test(`blocked people: Unblock, ${why}: still on the list, and the user is told`, async () => {
    const page = await blockedPage(BLOCKS, server);
    await page.unblock(0);
    assert.match(page.row(0), /^Bob/);
    assert.equal(env.alerts.at(-1).title, 'Could not unblock');
  });
}

test('blocked people: an older server sends no names, nobody is blocked, the list does not load', async () => {
  let page = await blockedPage({ body: { blocked: ['u2'] } });
  assert.equal(page.row(0), '(unknown)Unblock');
  page = await blockedPage({ body: { blocked: [], people: [] } });
  assert.match(text(page.list().ListEmptyComponent), /not blocked anybody/);
  page = await blockedPage({ status: 500 });
  assert.match(text(page.screen()), /Could not load the list/);
});

// ── What may be offensive is covered ─────────────────────────────────

/** Our own components in it replaced by what they draw. */
const drawn = n => (Array.isArray(n) ? n.map(drawn) : typeof n?.type === 'function' ? drawn(n.type(n.props))
  : n?.props ? { ...n, props: { ...n.props, children: drawn(n.props.children) } } : n);
/** All words on the screen, and those that VoiceOver reads or iOS shows above it. */
const words = n => nodes(drawn(n)).map(k => `${k.type === 'Text' ? text(k) : ''} ${k.props.accessibilityLabel ?? ''} ${k.props.options?.title ?? ''}`).join('\n');
const showButtons = n => nodes(drawn(n)).filter(k => k.props.accessibilityLabel?.startsWith('Show this ')).map(k => k.props);

/** `fullInbox`, where Mia's request and what Bob shows of himself are rude. */
const rudeInbox = (change, mark = { offensive: true }) => fullInbox(change, has => {
  Object.assign(has.leads[1], { fromName: 'RUDE', fromEmail: 'rude@web.example', message: 'RUDE words', ...mark });
  for (const c of has.connections) Object.assign(c, { name: 'RUDE', email: 'rude@web.example', placeName: 'RUDE', eventName: 'RUDE', ...mark });
});
const COVERED = 'this person this person Eve this request Zoe';

test('Inbox: what may be offensive is covered until "Show", each entry for itself, and again when the user comes back', async () => {
  const i = await rudeInbox();
  const stored = new Map(env.storage);
  assert.equal(i.names(), COVERED);
  assert.doesNotMatch(words(i.rows()), /rude/i);
  assert.equal(words(i.rows()).match(/Hidden: this entry may be offensive\./g).length, 2);
  assert.equal(words(i.rows()).match(/Hidden: this message may be offensive\./g).length, 1);
  // When it came is what tells one covered entry from the next.
  for (const at of ['2026-12-20T10:00:00Z', '2026-12-21T10:00:00Z', '2026-12-24T10:00:00Z']) assert.ok(words(i.rows()).includes(`offensive.\n${new Date(at).toLocaleString()}`), at);
  assert.match(words(i.rows()), /Eve[^]*Hi[^]*Zoe/);

  const [first,, message] = showButtons(i.rows());
  message.onPress();
  assert.equal(i.names(), 'this person this person Eve RUDE Zoe');
  assert.match(words(i.rows()), /RUDE words[^]*rude@web\.example/);
  first.onPress();
  assert.equal(i.names(), 'RUDE this person Eve RUDE Zoe');
  assert.equal(showButtons(i.rows()).length, 1);

  env.blur();
  assert.equal(i.names(), COVERED);
  assert.deepEqual([i.changes(), env.storage], [[], stored]);
});

test('Inbox: VoiceOver finds "Show": it is a button and in nothing else that can be tapped', async () => {
  const i = await rudeInbox();
  assert.deepEqual(showButtons(i.rows()).map(p => [p.accessibilityLabel, p.accessibilityRole]),
    [['Show this entry', 'button'], ['Show this entry', 'button'], ['Show this message', 'button']]);
  for (const n of nodes(drawn(i.rows())).filter(n => n.type === 'Pressable')) assert.ok(!nodes(n.props.children).some(k => k.type === 'Pressable'));
});

for (const [who, taps, request, left] of [
  ['this person', ['Block', 'Block'], ['POST', '/v1/blocks', { userId: 'u2' }], 'Eve this request Zoe'],
  ['this person', ['Report', 'Report'], ['POST', '/v1/reports', { kind: 'connection', id: 's1' }], COVERED],
  ['this request', ['Delete', 'Delete'], ['DELETE', '/v1/leads/lead-Mia', undefined], 'this person this person Eve Zoe'],
  ['this request', ['Report', 'Report'], ['POST', '/v1/reports', { kind: 'lead', id: 'lead-Mia' }], 'this person this person Eve Zoe'],
]) {
  test(`Inbox: ${taps[0]} on ${who}, which is covered: done, and nothing of it is shown`, async () => {
    const i = await rudeInbox((c, has) => {
      if (c.url.endsWith('/v1/blocks')) has.connections = [];
      if (c.method === 'DELETE' || c.body.kind === 'lead') has.leads = has.leads.filter(l => l.id !== 'lead-Mia');
      return { status: 204 };
    });
    await i.choose(who, ...taps);
    await quiet();
    assert.deepEqual(i.changes(), [request]);
    assert.equal(i.names(), left);
    assert.doesNotMatch(words(i.rows()) + JSON.stringify(env.alerts), /rude/i);
  });
}

test('Inbox: an older server does not say what is offensive: all is shown', async () => {
  const i = await rudeInbox(undefined, {});
  assert.equal(i.names(), 'RUDE RUDE Eve RUDE Zoe');
  assert.match(words(i.rows()), /📍 RUDE · 📅 RUDE[^]*RUDE words/);
  assert.doesNotMatch(words(i.rows()), /Hidden/);
});

test('blocked people: an offensive name is covered until "Show", and Unblock works without it', async () => {
  const page = await blockedPage({ body: { blocked: ['u2', 'u3'], people: [{ userId: 'u2', name: 'RUDE', offensive: true }, { userId: 'u3', name: 'Eve' }] } });
  const row = i => page.list().renderItem({ item: page.list().data[i] });
  assert.doesNotMatch(words([row(0), row(1)]), /rude/i);
  assert.match(words(row(0)), /Hidden: this name may be offensive\.[^]*Unblock this person/);
  assert.match(words(row(1)), /Eve[^]*Unblock Eve/);
  showButtons(row(0))[0].onPress();
  assert.match(words(row(0)), /RUDE[^]*Unblock RUDE/);
  await page.unblock(0);
  assert.equal(page.count(), 1);
});

test('a scanned card that may be offensive: covered on every page of it until "Show"', async () => {
  const w = cardServer();
  const p = await phone({ signedIn: true, server: w.server });
  w.card = slug => ({ body: { ...person(slug), name: 'RUDE', title: 'RUDE', offensive: true } });
  w.far('far');
  const open = async (file, params) => {
    env.params = params;
    const page = mount(require(path.join(ROOT, `app/scan/${file}.tsx`)).default);
    page();
    await quiet();
    return page;
  };
  const uncover = page => {
    assert.doesNotMatch(words(page()), /rude/i);
    assert.match(words(page()), /Hidden: this card may be offensive\./);
    showButtons(page())[0].onPress();
    assert.match(words(page()), /RUDE/);
  };

  const save = await open('save', await scanCode('https://web.test/c/near'));
  assert.match(words(save()), /Reveal me to this contact/);
  assert.match(words(save()), /writes what is hidden above into your contacts/);
  uncover(save);
  assert.doesNotMatch(words(save()), /hidden above/);
  await button(save(), 'Save').onPress();

  const list = await openTab('scanned');
  const rows = () => { const { data, renderItem } = nodes(list()).find(n => n.type === 'FlatList').props; return data.map(item => renderItem({ item })); };
  await comes('the card of the other phone', () => (words(rows()).match(/Hidden: this card/g) ?? []).length === 2);
  assert.doesNotMatch(words(rows()), /rude/i);

  const { card } = w;
  for (const { id } of await p.lib('scans').listScans()) {
    for (const answer of [card, unreachable]) {
      w.card = answer;
      const page = await open('[id]', { id });
      button(page(), 'Delete contact').onPress();
      assert.match(env.alerts.at(-1).text, /^Remove this contact from/);
      uncover(page);
    }
  }

  // Its owner has changed it since: what the server says now counts.
  w.card = slug => { const { body } = card(slug); return { body: { ...body, name: 'Ada', title: '', offensive: undefined } }; };
  const page = await open('[id]', { id: (await p.lib('scans').listScans())[0].id });
  assert.match(words(page()), /Ada/);
  assert.doesNotMatch(words(page()), /Hidden/);
});

test('the Scanned list shows a card as the page of the contact has last got it: covered, changed, or as it was', async () => {
  const w = cardServer();
  // Stored by an older version, which had no mark, with the notes of the user.
  const old = { id: 'x', targetSlug: 'near', cardSnapshot: { name: 'RUDE' }, notes: 'mine', tags: ['fair'], scannedAt: '2026-12-20T10:00:00Z', createdAt: '2026-12-20T10:00:00Z', updatedAt: '2026-12-20T10:00:00Z' };
  const p = await phone({ scans: [old], server: w.server });
  const open = async answer => {
    w.card = answer;
    env.params = { id: 'x' };
    mount(require(path.join(ROOT, 'app/scan/[id].tsx')).default)();
    await quiet();
    return names(await openTab('scanned'));
  };
  const card = more => () => ({ body: { ...person('near'), ...more } });

  assert.deepEqual(await open(card({ name: 'RUDE', offensive: true })), ['Hidden: this card may be offensive.']);
  assert.deepEqual(await open(unreachable), ['Hidden: this card may be offensive.']);
  assert.deepEqual(await open(refuses(404)), ['Hidden: this card may be offensive.']);
  assert.deepEqual(await open(card({ name: 'Ada', photoUrl: null })), ['Ada']);
  // Answered, but not with a card: the contact stays as it is, on its page too.
  for (const body of ['<html>Welcome to our network</html>', {}, [], null]) {
    assert.deepEqual(await open(() => ({ body })), ['Ada'], JSON.stringify(body));
    const page = mount(require(path.join(ROOT, 'app/scan/[id].tsx')).default);
    env.params = { id: 'x' };
    page();
    await quiet();
    assert.match(words(page()), /Ada/);
  }
  const [{ cardSnapshot, ...rest }] = await p.lib('scans').listScans();
  assert.deepEqual([cardSnapshot.phones, cardSnapshot.photoUrl], [['1', '2'], undefined]);
  delete old.cardSnapshot;
  assert.deepEqual(rest, old);

  // Deleted before the answer is there: it does not come back.
  let done;
  w.card = () => new Promise(r => { done = () => r(card({ name: 'Ada' })()); });
  mount(require(path.join(ROOT, 'app/scan/[id].tsx')).default)();
  await quiet();
  await p.lib('scans').deleteScan('x');
  done();
  await quiet();
  assert.deepEqual(await p.lib('scans').listScans(), []);
});

test('error screen: the name in the address of a shared file stays out of the report', async () => {
  await phone();
  const { ErrorBoundary } = require(path.join(ROOT, 'components/ErrorBoundary.tsx'));
  const [real, e] = [console.error, new Error('No such file: file:///cache/Ada-Lovelace.vcf')];
  console.error = () => {};
  try { new ErrorBoundary().componentDidCatch(e, { componentStack: 'in CardView' }); } finally { console.error = real; }
  await quiet();
  assert.match(env.logged, /No such file.*in CardView/s);
  assert.doesNotMatch(env.logged, /Lovelace/);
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

/** Deletes the account, and has no card to attach to it before. */
const deletes = c => (c.url.endsWith('/v1/cards/claim') ? { body: { claimed: [], userCards: [] } } : { status: 204 });

test('delete account while two versions of a card are here: both go, a card that is only of this phone stays', async () => {
  const p = await phone({ signedIn: true, cards: [HERE, CARD, { ...HERE, id: 'c5', slug: 'own' }], server: deletes });
  await p.lib('auth').deleteAccount();
  assert.deepEqual(p.cards().map(c => c.id), ['c5']);
});

test('delete account while a choice of another account is open on this phone: its version stays', async () => {
  const theirs = { ...HERE, id: 'c8', slug: 'theirs' };
  const p = await phone({ signedIn: true, cards: [CARD, theirs, { ...theirs, id: 'c7', userId: 'u2' }], server: deletes });
  await p.lib('auth').deleteAccount();
  assert.deepEqual(p.cards().map(c => c.id), ['c8']);
});

test('INSTALL_WAY=own-account: no Sign in with Apple, neither in the app nor on the Account tab', async () => {
  const build = way => {
    if (way) process.env.INSTALL_WAY = way;
    try { return require(path.join(ROOT, 'app.config.js'))({ config: require(path.join(ROOT, 'app.json')).expo }); } finally { delete process.env.INSTALL_WAY; }
  };
  const [plain, team, own] = [undefined, 'team', 'own-account'].map(build);
  assert.deepEqual([plain, team], [require(path.join(ROOT, 'app.json')).expo, plain]);
  const { mods, extra: { appleSignIn: shown, ...rest }, ...same } = own;
  assert.deepEqual([shown, { ...same, extra: rest }], [false, team]);
  const { modResults } = await mods.ios.entitlements({ modResults: { 'com.apple.developer.applesignin': ['Default'], other: 1 } });
  assert.deepEqual(modResults, { other: 1 });

  const { extra } = stubs['expo-constants'].default.expoConfig;
  for (const { extra: { appleSignIn } } of [team, own]) {
    if (appleSignIn !== undefined) extra.appleSignIn = appleSignIn;
    try {
      await phone();
      const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
      screen();
      await quiet();
      assert.equal(!!appleButton(screen()), appleSignIn !== false);
      assert.ok(button(screen(), 'Continue with LinkedIn'));
    } finally { delete extra.appleSignIn; }
  }
});

for (const [scheme, style] of [['light', 2], ['dark', 0]]) {
  test(`Account tab, ${scheme}: Apple's own button, ${style ? 'black' : 'white'}, as high as the one of LinkedIn`, async () => {
    await phone();
    env.scheme = scheme;
    const tree = (await openTab('account'))();
    const apple = appleButton(tree), linkedIn = button(tree, 'Continue with LinkedIn');
    assert.deepEqual([apple.buttonType, apple.buttonStyle], [0, style]);
    const [a, l] = [apple, linkedIn].map(b => Object.assign({}, ...b.style.filter(Boolean)));
    assert.ok(a.height >= 44);
    assert.deepEqual([a.height, apple.cornerRadius], [l.height, l.borderRadius]);
  });
}

test('Account tab: the real version, and no switch that does nothing', async () => {
  await phone();
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default)();
  assert.match(text(screen), /Version1\.2\.3 \(77\)/);
  assert.equal(nodes(screen).filter(n => n.type === 'Switch').length, 0);
  assert.doesNotMatch(text(screen), /contacts current/i);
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
  assert.equal(env.alerts.at(-1).title, 'Deletion not confirmed');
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

/** As the real server once the account is deleted: the list falls back to the device, a new
 *  card is refused, and made without a session. `until`: what a refusal waits for. */
const afterDeletion = until => {
  const published = [];
  const server = async c => {
    if (c.url.endsWith('/v1/cards') && c.method === 'GET') return { body: [] };
    if (!c.headers.Authorization) { published.push(c.body); return { status: 201, body: { ...c.body, id: 'c9', slug: 'pub' } }; }
    await until(c);
    return { status: 401 };
  };
  return { published, server };
};
const LOCAL = [CARD, { ...CARD, id: 'c2', slug: 'abd' }, { ...CARD, id: 'c3', slug: 'abe' }, { ...DRAFT, id: 'local-1', name: 'Never sent' }];

test('delete account, answer lost, app started again: two requests are refused together, nothing is published', async () => {
  let posted;
  const post = new Promise(r => { posted = r; });
  // The answer about the account arrives just before the one about the new card.
  const s = afterDeletion(c => (c.method === 'POST' ? (posted(), settle()) : post));
  const p = await phone({ signedIn: true, cards: LOCAL, scans: [SCAN], server: s.server });
  env.keychain.set('dynolabs.session.deletion', '1');
  env.slow = 2;
  restart();
  const list = p.lib('sync').listCardsRemoteOrLocal();
  await p.lib('auth').bootAuth();
  await list;
  await erased(p);
  assert.deepEqual(s.published, []);
  assert.deepEqual(env.alerts.map(a => a.title), ['Account deleted']);
});

for (const [how, lost] of [['answered', false], ['answer lost', true]]) {
  test(`account being deleted while a new card is sent, ${how}: the card is not published`, async () => {
    let go;
    const s = afterDeletion(c => c.method === 'DELETE' && new Promise((r, no) => { go = lost ? () => no(new TypeError('Network request failed')) : r; }));
    const p = await phone({ signedIn: true, cards: LOCAL.slice(3), server: async c => {
      const refused = await s.server(c);
      return c.method === 'DELETE' ? { status: 204 } : refused;
    } });
    env.slow = 2;
    const gone = p.lib('auth').deleteAccount().catch(e => e.message);
    await comes('the deletion on the server', () => go);
    const list = p.lib('sync').listCardsRemoteOrLocal();
    await comes('the new card on the server', () => p.calls('POST').length);
    await new Promise(r => { setTimeout(r, 30); });
    assert.equal(p.signedIn(), true); // the deletion is not answered yet
    go();
    assert.equal(await gone, undefined); // a refused request settles it, also without an answer
    const { notice } = await list;
    assert.deepEqual(s.published, []);
    assert.deepEqual(p.cards(), []);
    assert.equal(notice, undefined);
    assert.deepEqual(env.alerts.map(a => a.title), lost ? ['Account deleted'] : []);
    env.slow = 0; // openTab waits for a fast phone only; what is left would run into the next test
    await openTab('index');
    assert.deepEqual(s.published, []);
  });
}

test('Cards tab open while the deletion ends: its cards leave the screen', async () => {
  const s = afterDeletion(() => new Promise(r => { setTimeout(r, 30); }));
  const p = await phone({ signedIn: true, cards: LOCAL.slice(0, 3), server: s.server });
  env.keychain.set('dynolabs.session.deletion', '1');
  env.slow = 2;
  restart();
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/index.tsx')).default);
  const shown = () => nodes(screen()).find(n => n.type === 'FlatList')?.props.data.length ?? 0;
  shown();
  const booted = p.lib('auth').bootAuth();
  await comes('the cards', shown);
  assert.equal(shown(), 3);
  await booted;
  await comes('the message', () => env.alerts.length);
  await new Promise(r => { setTimeout(r, 20); });
  await erased(p);
  assert.equal(shown(), 0);
});

const UNSENT = n => ({ ...DRAFT, id: `local-${n}`, name: `Unsent ${n}` });
/** The Account tab after a tap on "Delete account", on a server that has done it. `s.go()` ends
 *  the request: with the answer `status`, or with none. `rest`: other requests, if not refused. */
async function tapDelete({ lost, status = 204, token = true, rest = () => undefined, ...stored }) {
  const s = afterDeletion(settle);
  const p = await phone({ signedIn: token, ...stored, server: async c => {
    if (c.method !== 'DELETE') return (await rest(c)) ?? s.server(c);
    await new Promise((r, no) => { s.go = lost ? () => no(new TypeError('Network request failed')) : r; });
    return { status };
  } });
  env.slow = 2;
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
  screen();
  await quiet();
  button(screen(), 'Delete account').onPress();
  const done = answer('Delete account');
  await comes('the deletion on the server', () => s.go);
  return { s, p, screen, end: () => { s.go(); return done; } };
}
const pause = ms => new Promise(r => { setTimeout(r, ms); });

for (const lost of [false, true]) {
  const how = lost ? 'its answer gets lost' : 'it is answered';
  test(`account being deleted, ${how}, two unsent cards: neither is published`, async () => {
    const { s, p, end } = await tapDelete({ lost, cards: [CARD, UNSENT(1), UNSENT(2)] });
    const list = p.lib('sync').listCardsRemoteOrLocal();
    await pause(50);
    await end();
    await list;
    await pause(20);
    assert.deepEqual([s.published, p.cards(), p.signedIn()], [[], [], false]);
  });

  test(`account being deleted, ${how}, the Inbox is refused before the Cards tab opens: nothing is published`, async () => {
    const { s, p, end } = await tapDelete({ lost, cards: [CARD, UNSENT(1)] });
    const inbox = p.lib('api').api.scansInbox().catch(() => {});
    await pause(20);
    if (lost) await end();
    const list = p.lib('sync').listCardsRemoteOrLocal();
    await pause(50);
    if (!lost) await end();
    await Promise.all([list, inbox]);
    assert.deepEqual([s.published, p.cards(), p.signedIn()], [[], [], false]);
  });
}

test('account being deleted, a request is refused, the app is closed before the answer: the next start finishes it', async () => {
  const { s, p } = await tapDelete({ lost: true, cards: [CARD, UNSENT(1)], scans: [SCAN] });
  void p.lib('sync').listCardsRemoteOrLocal();
  await pause(50);
  restart();
  const list = p.lib('sync').listCardsRemoteOrLocal();
  await p.lib('auth').bootAuth();
  await list;
  await comes('the message', () => env.alerts.some(a => a.title === 'Account deleted'));
  await erased(p);
  assert.deepEqual(s.published, []);
});

test('delete account, answer lost, then "Sign out": what was never sent stays here and is not published until it is saved again', async () => {
  const { s, p, screen, end } = await tapDelete({ lost: true, cards: [CARD, UNSENT(1)] });
  assert.equal(button(screen(), 'Sign out').disabled, true); // while nobody knows
  await end();
  assert.ok(!button(screen(), 'Sign out').disabled);
  await button(screen(), 'Sign out').onPress();
  env.slow = 0;
  await openTab('index');
  assert.deepEqual(s.published, []);
  assert.deepEqual(p.cards().map(c => c.name), ['Ada', 'Unsent 1']);
  await rename(await edit('local-1'), 'Unsent 1', 'Mine');
  await openTab('index');
  assert.deepEqual(s.published.map(c => c.name), ['Mine']);
});

test('delete account, answer lost while a request is refused: a later 401 of the next account erases nothing of it', async () => {
  let expired = false;
  const { p, end } = await tapDelete({ lost: true, cards: [CARD], rest: c => {
    if (c.url.endsWith('/v1/auth/apple')) return { body: { token: 'tok2', user: { id: 'u2' } } };
    if (c.url.endsWith('/v1/cards/claim')) return { body: { claimed: [], userCards: [{ ...CARD, id: 'n1', slug: 'new', userId: 'u2' }] } };
    if (c.headers.Authorization === 'Bearer tok2') return expired ? { status: 401 } : { body: [] };
  } });
  const inbox = p.lib('api').api.scansInbox().catch(() => {});
  await pause(20);
  await end();
  await inbox;
  const told = env.alerts.length;
  await p.lib('auth').signInWithApple();
  expired = true;
  await p.lib('api').api.scansInbox().catch(() => {});
  assert.deepEqual(p.cards().map(c => c.slug), ['new']);
  assert.equal(env.alerts.length, told);
});

test('delete account, answer lost, the phone is cleaned up at the next start and the list then fails: the Cards tab stays empty', async () => {
  const p = await phone({ signedIn: true, cards: LOCAL.slice(0, 3), server: async c => {
    if (c.url.endsWith('/v1/cards')) { await pause(100); return unreachable(); }
    return { status: 401 };
  } });
  env.keychain.set('dynolabs.session.deletion', '1');
  restart();
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/index.tsx')).default);
  const shown = () => nodes(screen()).find(n => n.type === 'FlatList')?.props.data.length ?? 0;
  shown();
  await p.lib('auth').bootAuth();
  await comes('the message', () => env.alerts.length);
  await pause(150);
  await erased(p);
  assert.equal(shown(), 0);
});

for (const [how, reply] of [['gets no answer', unreachable], ['is answered', () => ({ body: CARD })]]) {
  test(`the account is deleted while an edit is on its way, and that ${how}: the card does not come back`, async () => {
    let go;
    const p = await phone({ signedIn: true, cards: [CARD], server: async c => {
      if (c.method === 'DELETE') return { status: 204 };
      await new Promise(r => { go = r; });
      return reply();
    } });
    const saved = p.lib('sync').updateCardSynced({ ...CARD, name: 'Eve' }, CARD).catch(e => e);
    await comes('the edit on the server', () => go);
    await p.lib('auth').deleteAccount();
    go();
    await saved;
    assert.deepEqual(p.cards(), []);
  });
}

/** A session as the server makes it, with so many days left. */
const session = days => ['{}', JSON.stringify({ uid: 'u1 ???>>>', exp: Math.floor(Date.now() / 1000 + days * 86_400) }), 'x']
  .map(part => Buffer.from(part).toString('base64url')).join('.');
const kept = async (p, names) => {
  assert.deepEqual(p.cards().map(c => c.name), names);
  assert.equal((await p.lib('scans').listScans()).length, 1);
  assert.equal(p.signedIn(), false);
  assert.equal(env.keychain.size, 0);
};

for (const [days, over] of [[-40, true], [0.5, true], [40, false]]) { // half a day: the phone's clock may be wrong
  const left = `the session has ${days} days left`;

  test(`delete account, no answer, a request is refused, ${left}: ${over ? 'nothing is erased' : 'deleted'}, one message`, async () => {
    const { s, p, end } = await tapDelete({ lost: true, token: session(days), cards: [CARD, UNSENT(1)], scans: [SCAN] });
    const list = p.lib('sync').listCardsRemoteOrLocal();
    await pause(50);
    await end();
    await list;
    await pause(20);
    if (over) await kept(p, ['Ada', 'Unsent 1']);
    else await erased(p);
    assert.deepEqual(env.alerts.slice(1).map(a => a.title), [over ? 'You have been signed out' : 'Account deleted']);
    assert.deepEqual(s.published, []);
  });

  test(`delete account, answer lost, app started again, ${left}: ${over ? 'nothing is erased' : 'deleted'}, nothing is published`, async () => {
    const s = afterDeletion(settle);
    const p = await phone({ signedIn: session(days), cards: [CARD, UNSENT(1)], scans: [SCAN], server: s.server });
    env.keychain.set('dynolabs.session.deletion', '1');
    restart();
    const list = p.lib('sync').listCardsRemoteOrLocal();
    await p.lib('auth').bootAuth();
    await list;
    await quiet();
    if (over) await kept(p, ['Ada', 'Unsent 1']);
    else await erased(p);
    assert.equal(env.alerts.length, over ? 0 : 1);
    assert.deepEqual(s.published, []);
  });

  test(`delete account a second time, ${left}: ${over ? 'the user reads that the session ended' : 'deleted'}`, async () => {
    const p = await phone({ signedIn: session(days), cards: [CARD], scans: [SCAN], server: c => (p.calls('DELETE').length === 1 && c.method === 'DELETE' ? unreachable() : { status: 401 }) });
    const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
    screen();
    await settle();
    for (let i = 0; i < 2; i++) {
      button(screen(), 'Delete account').onPress();
      await answer('Delete account');
    }
    if (over) await kept(p, ['Ada']);
    else await erased(p);
    assert.equal(env.alerts.at(-1).title, over ? 'You have been signed out' : 'Account deleted');
  });
}

test('signed out while "Delete account?" is on the screen, then a tap on "Delete account": nothing is sent, no mark stays, the user is told', async () => {
  const p = await phone({ signedIn: true, cards: [CARD], scans: [SCAN], server: refuses(401) });
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
  screen();
  await settle();
  button(screen(), 'Delete account').onPress();
  await p.lib('api').api.scansInbox().catch(() => {});
  await answer('Delete account');
  assert.deepEqual(p.calls('DELETE'), []);
  await kept(p, ['Ada']);
  assert.equal(env.alerts.at(-1).title, 'You have been signed out');
});

for (const [how, reply] of [['gets no answer', unreachable], ['is answered with 401', refuses(401)]]) {
  test(`"Delete account" is tapped just when a refused session ends, and ${how}: no mark stays, a later 401 erases nothing`, async () => {
    let expired = false;
    const p = await phone({ signedIn: true, cards: [CARD], scans: [SCAN], server: c => {
      if (c.method === 'DELETE') return reply();
      if (c.url.endsWith('/v1/auth/apple')) return { body: { token: 'tok2', user: { id: 'u1' } } };
      if (c.url.endsWith('/v1/cards/claim')) return { body: {} };
      return c.headers.Authorization === 'Bearer tok2' && !expired ? { body: [] } : { status: 401 };
    } });
    env.slow = 5;
    const inbox = p.lib('api').api.scansInbox().catch(() => {});
    await comes('the end of the session', () => !env.keychain.has('dynolabs.session.user'));
    assert.equal(p.signedIn(), true);
    await assert.rejects(p.lib('auth').deleteAccount(), { status: 401 });
    await inbox;
    assert.equal(env.keychain.size, 0);
    env.slow = 0;
    await p.lib('auth').signInWithApple();
    expired = true;
    await p.lib('api').api.scansInbox().catch(() => {});
    await kept(p, ['Ada']);
    assert.deepEqual(env.alerts, []);
  });
}

for (const how of ['answered with 401', 'lost on its way', 'not sent, the session had just ended']) {
  test(`delete account, ${how}: a card that was never sent stays here and is not published until it is saved again`, async () => {
    const published = [];
    const p = await phone({ signedIn: true, cards: [CARD, UNSENT(1)], server: c => {
      if (c.method === 'DELETE' && how.startsWith('lost')) unreachable();
      if (c.headers.Authorization && !how.startsWith('lost')) return { status: 401 };
      if (c.url.endsWith('/v1/cards/claim')) return { body: { claimed: [], userCards: [] } };
      if (c.method === 'POST') published.push(c.body.name);
      return { body: c.method === 'POST' ? { ...c.body, id: 'c9', slug: 'pub' } : [] };
    } });
    const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
    screen();
    await settle();
    button(screen(), 'Delete account').onPress();
    if (how.startsWith('not')) await p.lib('api').api.scansInbox().catch(() => {});
    await answer('Delete account');
    await openTab('index');
    assert.deepEqual([published, p.cards().map(c => c.name)], [[], ['Ada', 'Unsent 1']]);
    await rename(await edit('local-1'), 'Unsent 1', 'Mine');
    await openTab('index');
    assert.deepEqual(published, ['Mine']);
  });
}

test('the deletion is answered with 401 while a card is on its way in that session: the card is not published', async () => {
  const { s, p, end } = await tapDelete({ status: 401, cards: [CARD, UNSENT(1)] });
  const list = p.lib('sync').listCardsRemoteOrLocal();
  await comes('the card on the server', () => p.calls('POST').length);
  await end();
  await list;
  assert.deepEqual([s.published, p.cards().map(c => c.name)], [[], ['Ada', 'Unsent 1']]);
});

test('a card is made while the deletion is on its way, and both are answered with 401: the form keeps it, it is not published', async () => {
  const { s, p, end } = await tapDelete({ status: 401, cards: [CARD] });
  const saved = p.lib('sync').createCardSynced(DRAFT).catch(e => e.message);
  await comes('the card on the server', () => p.calls('POST').length);
  await end();
  assert.match(await saved, /signed out/);
  assert.deepEqual([s.published, p.cards().length], [[], 1]);
});

test('a card reaches the server just before the deletion, and its answer comes about when the phone is cleaned up: it does not come back', async () => {
  for (let at = -40; at <= 60; at += 4) { // below 0 the card is answered first
    const go = {};
    const p = await phone({ signedIn: true, cards: [CARD, UNSENT(1)], server: async c => {
      if (c.method === 'GET') return { body: [CARD] };
      await new Promise(r => { go[c.method] = r; });
      return c.method === 'DELETE' ? { status: 204 } : { status: 201, body: { ...c.body, id: 'c9', slug: 'pub', userId: 'u1' } };
    } });
    const list = p.lib('sync').listCardsRemoteOrLocal();
    await comes('the card on the server', () => go.POST);
    const gone = p.lib('auth').deleteAccount();
    await comes('the deletion on the server', () => go.DELETE);
    env.slow = 6;
    const [first, second] = at < 0 ? ['POST', 'DELETE'] : ['DELETE', 'POST'];
    go[first]();
    await pause(Math.abs(at));
    go[second]();
    await gone;
    const { notice } = await list;
    assert.deepEqual([p.cards(), notice], [[], undefined], `answered after ${at} ms`);
  }
});

const TWO = [CARD, { ...CARD, id: 'c2', slug: 'def' }];
for (const [what, ask, listed] of [
  ['cards of another phone', p => p.lib('sync').listCardsRemoteOrLocal(), TWO],
  ['scanned contacts', p => p.lib('scans').pullServerScans(), [{ id: 'r1', targetSlug: 'other', scannedAt: '2026-12-01T10:00:00Z', createdAt: '2026-12-01T10:00:00Z' }]],
]) {
  test(`${what} are listed just before the deletion, and the list comes about when the phone is cleaned up: they do not come back`, async () => {
    for (let at = -40; at <= 60; at += 4) { // below 0 the list is answered first
      const go = {};
      const p = await phone({ signedIn: true, cards: [CARD], server: async c => {
        await new Promise(r => { go[c.method] = r; });
        return c.method === 'DELETE' ? { status: 204 } : { body: listed };
      } });
      const list = ask(p);
      await comes('the question for the list', () => go.GET);
      const gone = p.lib('auth').deleteAccount();
      await comes('the deletion on the server', () => go.DELETE);
      env.slow = 6;
      const [first, second] = at < 0 ? ['GET', 'DELETE'] : ['DELETE', 'GET'];
      go[first]();
      await pause(Math.abs(at));
      go[second]();
      await gone;
      await list;
      assert.deepEqual([p.cards(), await p.lib('scans').listScans()], [[], []], `answered after ${at} ms`);
    }
  });

  test(`${what} are listed when the clean-up is over: they do not come back`, async () => {
    const go = {};
    const p = await phone({ signedIn: true, cards: [CARD], server: async c => {
      if (c.method === 'DELETE') return { status: 204 };
      await new Promise(r => { go.GET = r; });
      return { body: listed };
    } });
    const list = ask(p);
    await comes('the question for the list', () => go.GET);
    await p.lib('auth').deleteAccount();
    go.GET();
    await list;
    assert.deepEqual([p.cards(), await p.lib('scans').listScans()], [[], []]);
  });
}

test('the app starts, and the first list of the Cards tab is answered after the account was deleted: nothing comes back', async () => {
  const go = {};
  const p = await phone({ signedIn: true, cards: [CARD], server: async c => {
    if (c.method === 'DELETE') return { status: 204 };
    if (!c.url.endsWith('/v1/cards')) return { body: {} };
    await new Promise(r => { go.list = r; });
    return { body: TWO };
  } });
  restart();
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/index.tsx')).default);
  screen();
  await settle();
  await p.lib('auth').bootAuth();
  await comes('the list', () => go.list);
  assert.equal(p.calls('GET').find(c => c.url.endsWith('/v1/cards')).headers.Authorization, 'Bearer tok');
  await p.lib('auth').deleteAccount();
  assert.deepEqual(p.cards(), []);
  go.list();
  await pause(50);
  assert.deepEqual(p.cards().map(c => c.id), []);
  assert.equal(nodes(screen()).find(n => n.type === 'FlatList')?.props.data.length ?? 0, 0);
});

test('the app starts, and an unsent card is answered after the account was deleted: it does not come back', async () => {
  const go = {};
  const p = await phone({ signedIn: true, cards: [CARD, UNSENT(1)], server: async c => {
    if (c.method === 'DELETE') return { status: 204 };
    if (c.method === 'GET') return { body: [CARD] };
    await new Promise(r => { go.post = r; });
    return { status: 201, body: { ...c.body, id: 'c9', slug: 'pub', userId: 'u1' } };
  } });
  restart();
  const list = p.lib('sync').listCardsRemoteOrLocal();
  await p.lib('auth').bootAuth();
  await comes('the card', () => go.post);
  await p.lib('auth').deleteAccount();
  go.post();
  await list;
  assert.deepEqual(p.cards().map(c => c.id), []);
});

test('an unsent card is edited and saved while the deletion is on its way: it does not come back and is not published', async () => {
  const { s, p, end } = await tapDelete({ cards: [CARD, UNSENT(1)] });
  const list = p.lib('sync').listCardsRemoteOrLocal();
  await comes('the card on the server', () => p.calls('POST').length);
  env.slow = 0;
  const form = await edit('local-1');
  env.slow = 2;
  input(form, 'Unsent 1').onChangeText('Edited');
  const saved = button(form(), 'Save changes').onPress();
  await pause(30);
  await end();
  await list;
  await saved;
  await pause(30);
  const back = p.cards().map(c => [c.name, c.refused]);
  const told = env.alerts.map(a => a.title);
  env.slow = 0;
  await openTab('index');
  assert.deepEqual({ back, published: s.published.map(c => c.name) }, { back: [], published: [] }, `left the form: ${env.left}, alerts ${told}`);
});

test('a scan is answered after the account was deleted: nothing of it stays on this phone', async () => {
  const go = {};
  const p = await phone({ signedIn: true, scans: [{ ...SCAN, serverId: undefined, notes: '', scannedAt: '2026-12-01T10:00:00Z' }], server: async c => {
    if (c.method === 'DELETE') return { status: 204 };
    if (c.method === 'GET') return { body: [] };
    await new Promise(r => { go.POST = r; });
    return { status: 201, body: { id: 'r9' } };
  } });
  const push = p.lib('scans').pushLocalScans();
  await comes('the scan', () => go.POST);
  await p.lib('auth').deleteAccount();
  go.POST();
  await push;
  assert.deepEqual([await p.lib('scans').listScans(), JSON.parse(env.storage.get('dynolabs.scans.deleted.v1') ?? '[]')], [[], []]);
});

test('a card was refused, another is on its way, the account is deleted: no notice about a card that is gone', async () => {
  const go = {};
  let n = 0;
  const p = await phone({ signedIn: true, cards: [CARD, UNSENT(1), UNSENT(2)], server: async c => {
    if (c.method === 'DELETE') return { status: 204 };
    if (c.method === 'GET') return { body: TWO };
    if (++n === 1) return { status: 400 };
    await new Promise(r => { go.POST = r; });
    return { status: 201, body: { ...c.body, id: 'c9', slug: 'pub', userId: 'u1' } };
  } });
  const list = p.lib('sync').listCardsRemoteOrLocal();
  await comes('the second card', () => go.POST);
  await p.lib('auth').deleteAccount();
  go.POST();
  const { notice, cards } = await list;
  assert.deepEqual([p.cards(), cards], [[], []]);
  assert.equal(notice, undefined);
});

test('the cards of an account are answered after it was deleted: they are not stored', async () => {
  const go = {};
  const p = await phone({ server: async c => {
    if (c.method === 'DELETE') return { status: 204 };
    if (c.url.endsWith('/v1/auth/apple')) return { body: { token: 'tok2', user: { id: 'u2' } } };
    if (c.url.endsWith('/v1/cards/claim')) { await new Promise(r => { go.claim = r; }); return { body: { claimed: [], userCards: TWO } }; }
    return { body: [] };
  } });
  const screen = mount(require(path.join(ROOT, 'app/(tabs)/account.tsx')).default);
  screen();
  await quiet();
  const signing = appleButton(screen()).onPress();
  await comes('the claim', () => go.claim);
  assert.equal(button(screen(), 'Delete account').disabled, true, 'the button is off while signing in');
  await p.lib('auth').deleteAccount();
  go.claim();
  await signing;
  assert.deepEqual(p.cards().map(c => c.id), []);
});

test('the choice between two versions of a card is answered after the account was deleted: the card is not stored', async () => {
  const go = {};
  const p = await phone({ signedIn: true, cards: [CARD], server: async c => {
    if (c.method === 'DELETE') return { status: 204 };
    await new Promise(r => { go.claim = r; });
    return { body: { claimed: [], resolved: [CARD], userCards: [CARD] } };
  } });
  const done = p.lib('auth').resolveConflict({ slug: 'abc', local: HERE, remote: CARD }, 'local');
  await comes('the claim', () => go.claim);
  await p.lib('auth').deleteAccount();
  go.claim();
  await done;
  assert.deepEqual(p.cards(), []);
});

test('scans deleted without a connection are looked up, and the list comes after the account was deleted: nothing of them stays', async () => {
  const go = {};
  const p = await phone({ signedIn: true, server: async c => {
    if (c.method === 'DELETE') return { status: 204 };
    await new Promise(r => { go.GET = r; });
    return { body: [{ id: 'r1', targetSlug: 'other', scannedAt: '2026-12-01T10:00:00Z', createdAt: '2026-12-01T10:00:00Z' }] };
  } });
  env.storage.set('dynolabs.scans.deleted.v1', JSON.stringify([{ id: 's1', account: 'u1', targetSlug: 'other', scannedAt: '2026-12-01T10:00:00Z' }]));
  const push = p.lib('scans').pushLocalScans();
  await comes('the question for the list', () => go.GET);
  await p.lib('auth').deleteAccount();
  go.GET();
  await push;
  assert.deepEqual(JSON.parse(env.storage.get('dynolabs.scans.deleted.v1')), []);
});

test('delete account, answer lost, a request is refused afterwards: the first message does not say that the account is still there', async () => {
  const { p, end } = await tapDelete({ lost: true, cards: [CARD] });
  await end();
  assert.equal(p.signedIn(), true);
  await p.lib('api').api.scansInbox().catch(() => {});
  await pause(20);
  await erased(p);
  assert.deepEqual(env.alerts.slice(1).map(a => a.title), ['Deletion not confirmed', 'Account deleted']);
});

test('app started after a lost deletion, the user asks again before the account has answered: that answer does not count', async () => {
  let go;
  const s = afterDeletion(settle);
  const p = await phone({ signedIn: true, cards: [CARD, UNSENT(1)], scans: [SCAN], server: async c => {
    if (c.method === 'DELETE') unreachable();
    if (go || !c.url.endsWith('/v1/users/me')) return s.server(c);
    await new Promise(r => { go = r; });
    return { body: { id: 'u1' } };
  } });
  env.keychain.set('dynolabs.session.deletion', '1');
  restart();
  await p.lib('auth').bootAuth();
  await comes('the question', () => go);
  await p.lib('auth').deleteAccount().catch(() => {});
  go();
  await quiet();
  restart();
  const list = p.lib('sync').listCardsRemoteOrLocal();
  await p.lib('auth').bootAuth();
  await list;
  await quiet();
  await erased(p);
  assert.deepEqual(s.published, []);
});

test('a card is saved in the form while the phone is cleaned up after a deletion: not published', async () => {
  for (let at = 0; at < 60; at += 4) {
    const s = afterDeletion(settle);
    const p = await phone({ signedIn: true, cards: LOCAL.slice(0, 3), scans: [SCAN], server: c => (c.method === 'DELETE' ? { status: 204 } : s.server(c)) });
    env.slow = 2;
    const gone = p.lib('auth').deleteAccount();
    await comes('the deletion on the server', () => p.calls('DELETE').length);
    await pause(at);
    const before = p.signedIn(); // after that it is a card of this phone
    await p.lib('sync').createCardSynced(DRAFT).catch(() => {});
    await gone;
    if (before) assert.deepEqual([s.published, p.cards()], [[], []], `saved after ${at} ms`);
  }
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
    const p = await phone({ signedIn: true, scans: [{ ...SCAN, reveal: true }], server: c => {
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
    assert.deepEqual(posts.map(c => [c.body.targetSlug, c.body.reveal]), sent ? [['other', false]] : []); // u1 wanted to be seen, not u2
    assert.equal((await p.lib('scans').listScans())[0].serverId, sent ? 'r9' : 'r1');
  });
}

test('another account signs in, its claim fails: its own scans are not sent a second time', async () => {
  const own = [{ id: 'x', targetSlug: 'x' }, { id: 'y', targetSlug: 'y' }];
  const p = await phone({ signedIn: true, scans: [SCAN], server: c => {
    if (c.headers.Authorization === 'Bearer tok') return { status: 401 };
    if (c.url.endsWith('/v1/auth/apple')) return { body: { token: 'tok2', user: { id: 'u2' } } };
    if (c.url.endsWith('/v1/cards/claim')) return { status: 503 };
    if (c.url.endsWith('/v1/scans')) return c.method === 'POST' ? { status: 201, body: { id: 'r9' } } : { body: own };
    return { body: [] };
  } });
  await p.lib('api').api.scansInbox().catch(() => {});
  await p.lib('auth').signInWithApple().catch(() => {});
  assert.equal(p.signedIn(), true);
  await p.lib('scans').pullServerScans();
  await p.lib('scans').pushLocalScans();
  assert.deepEqual(p.calls('POST').filter(c => c.url.endsWith('/v1/scans')).map(c => c.body.targetSlug), ['other']);
  assert.deepEqual((await p.lib('scans').listScans()).map(x => x.serverId).sort(), ['r9', 'x', 'y']);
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

// ── The pictures ─────────────────────────────────────────────────────

test('the app icon is 1024 x 1024 and has no alpha channel: Apple refuses another one', () => {
  const { expo } = JSON.parse(fs.readFileSync(path.join(ROOT, 'app.json'), 'utf8'));
  for (const file of [expo.icon, expo.ios.icon.light, expo.ios.icon.tinted]) {
    const png = fs.readFileSync(path.join(ROOT, file));
    assert.deepEqual([png.readUInt32BE(16), png.readUInt32BE(20)], [1024, 1024], file);
    assert.equal(png[25], 2, `${file}: colour type 2 is RGB`);
    assert.equal(png.includes('tRNS'), false, `${file}: a colour that is transparent`);
  }
});

test('no picture of the template of Expo is back', () => {
  const template = new Set([ // the first half of the sha256
    '119462bb78eb240a65c869fc067ee599', // icon.png
    '5f4c0a732b6325bf4071d9124d2ae67e', // splash-icon.png
    '9e3d0315a33c6799de601dd34cd8bf8c', // android-icon-foreground.png
    'a4e030697a7571b3e95d31860e4da55d', // favicon.png
    'fb139c2dee362ebf2070e23b96da6fc0', // android-icon-background.png
    '6371fc2c12e33ad2215a86c281db3d68', // android-icon-monochrome.png
  ]);
  const folder = path.join(ROOT, 'assets/images');
  assert.deepEqual(fs.readdirSync(folder).filter(name => template.has(
    createHash('sha256').update(fs.readFileSync(path.join(folder, name))).digest('hex').slice(0, 32),
  )), []);
});

// ── What iOS shows when the app asks ─────────────────────────────────

/** Info.plist as a prebuild writes it, with what the packages add. */
const infoPlist = way => JSON.parse(execFileSync(
  process.execPath, [path.join(ROOT, 'node_modules/expo/bin/cli'), 'config', '--type', 'introspect', '--json'],
  { cwd: ROOT, env: { ...process.env, INSTALL_WAY: way, EXPO_NO_TELEMETRY: '1' }, encoding: 'utf8' },
)).ios.infoPlist;

const ASKED = [
  'NSCalendarsFullAccessUsageDescription', 'NSCalendarsUsageDescription', 'NSCameraUsageDescription',
  'NSContactsUsageDescription', 'NSLocationWhenInUseUsageDescription',
  'NSPhotoLibraryAddUsageDescription',
  // Never asked: Apple's picker needs no permission. But expo-image-picker holds the code that asks, and
  // for that Apple wants the text.
  'NSPhotoLibraryUsageDescription',
  // Never asked. But expo-calendar looks at this permission when the app starts, and without the texts
  // that ends a release build.
  'NSRemindersFullAccessUsageDescription', 'NSRemindersUsageDescription',
];

for (const way of ['team', 'own-account']) {
  test(`permission texts, ${way}: one for all that the app asks for, nothing else, none in the words of Expo`, () => {
    const texts = Object.entries(infoPlist(way)).filter(([key]) => key.endsWith('UsageDescription'));
    assert.deepEqual(texts.map(([key]) => key).sort(), ASKED);
    for (const [key, text] of texts) assert.doesNotMatch(text, /^Allow |PRODUCT_NAME/, key);
  });
}

// ── Dark mode ────────────────────────────────────────────────────────

// Most texts have no colour of their own, and React Native writes those in black. In dark mode the pages
// behind them are nearly black. A `dark` block of expo-splash-screen would set this back to Automatic.
test('the app is light, also on an iPhone in dark mode', () => {
  assert.equal(infoPlist('team').UIUserInterfaceStyle, 'Light');
});
