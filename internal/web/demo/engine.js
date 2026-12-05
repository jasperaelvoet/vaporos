// demo/engine.js: vosd's API as the website's live demo answers it.
//
// The control center's pages run unchanged in the demo: core/api.js and
// core/live.js reach the network only through globalThis.vosTransport,
// which runtime.js fills with transport(createEngine(fixtures)). The engine
// answers /api/v1 as the dev server does (TestDevServer: the real api core
// with the fake services of devserver_*_test.go), from the same fixtures
// (fixtures/{base,presets,scripts}, exported as fixtures.js):
//
//   - the core: sessions and their CSRF token, setup codes, the login and
//     setup-code limits, JSON errors, 404/405 for unknown routes, and the
//     event stream with its replay (internal/api, internal/events);
//   - the services: each resource's document, its checks and messages, and
//     the events a change publishes, as the Go fake keeps them.
//
// TestFakeEnginesAgree (fake_engines_test.go) plays fixtures/vectors against
// both fakes and wants one transcript. A change to the Go fake that the
// vectors see needs the same change here.
//
// Time runs on a clock: the real one in the demo, a virtual one in the
// vectors (advance). What the services do later (a stage's progress, a
// restart, the idle policy) is a list of tasks, and everything the engine
// keeps is plain data, so save() and createEngine(fx, {restore}) carry a
// running update or a restart across the demo's page loads.
//
// Where it differs from the Go fake on purpose: no Host or source-address
// checks (there is one origin), setup cookies only from GET /setup (the
// installer pages set them; the engine reads the header or a cookie the
// transport holds), certificates among SSH keys are refused, and Go's JSON
// decoder's words after "bad request body:" are approximated.

export const DEV_PASSWORD = 'vaporvapor';
export const DEV_SETUP_CODE = 'ABCD-EFGH';
export const DEV_PIN = '1234';

const PREFIX = '/api/v1';

// Access levels (internal/api).
const PUBLIC = 'public';
const AUTHED = 'authed';
const SETUP = 'setup';
const AUTHED_OR_SETUP = 'authed-or-setup';

// ---------- plain data ----------

const isObj = (v) => v !== null && typeof v === 'object' && !Array.isArray(v);
const asObj = (v) => (isObj(v) ? v : {});
const asList = (v) => (Array.isArray(v) ? v : []);
const asStr = (v) => (typeof v === 'string' ? v : '');
const asNum = (v) => (typeof v === 'number' ? v : 0);
const clone = (v) => (v === undefined ? undefined : JSON.parse(JSON.stringify(v)));
const has = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

// mergePatch is RFC 7386: objects merge key by key, null deletes a key,
// anything else (arrays too) replaces the target. It changes target.
export function mergePatch(target, patch) {
  if (!isObj(patch)) return clone(patch);
  const out = isObj(target) ? target : {};
  for (const [k, v] of Object.entries(patch)) {
    if (v === null) delete out[k];
    else out[k] = mergePatch(out[k], v);
  }
  return out;
}

const UNIT = { s: 1e3, m: 60e3, h: 3600e3, d: 86400e3 };

// rfc3339 is a time as vosd writes it: UTC, whole seconds.
export const rfc3339 = (ms) => new Date(Math.floor(ms / 1000) * 1000).toISOString().replace('.000Z', 'Z');

// resolveTimes replaces "@now" and "@±<n><s|m|h|d>" with times relative to
// now, in place (devserver_fixtures_test.go resolveTimes).
export function resolveTimes(v, now) {
  if (Array.isArray(v)) {
    for (let i = 0; i < v.length; i++) v[i] = resolveTimes(v[i], now);
  } else if (isObj(v)) {
    for (const k of Object.keys(v)) v[k] = resolveTimes(v[k], now);
  } else if (typeof v === 'string') {
    const m = /^@(now|([+-])(\d+)([smhd]))$/.exec(v);
    if (m) return rfc3339(m[1] === 'now' ? now : now + (m[2] === '-' ? -1 : 1) * Number(m[3]) * UNIT[m[4]]);
  }
  return v;
}

const RFC3339_RE = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/;
const parseTime = (s) => (typeof s === 'string' && RFC3339_RE.test(s) ? Date.parse(s) : NaN);

// ---------- Go's words ----------

const SPACE = '\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000';
const TRIM_RE = new RegExp(`^[${SPACE}]+|[${SPACE}]+$`, 'g');
const FIELDS_RE = new RegExp(`[${SPACE}]+`);
// goTrim is strings.TrimSpace.
const goTrim = (s) => s.replace(TRIM_RE, '');
const goFields = (s) => goTrim(s).split(FIELDS_RE).filter(Boolean);
const PRINT_RE = /^[\p{L}\p{M}\p{N}\p{P}\p{S} ]$/u;
const utf8Len = (s) => new TextEncoder().encode(s).length;
const runeLen = (s) => Array.from(s).length;

// goQuote is %q (strconv.Quote).
export function goQuote(s) {
  let out = '"';
  for (const ch of s) {
    const c = ch.codePointAt(0);
    if (ch === '"' || ch === '\\') out += '\\' + ch;
    else if (PRINT_RE.test(ch)) out += ch;
    else if (c === 7) out += '\\a';
    else if (c === 8) out += '\\b';
    else if (c === 12) out += '\\f';
    else if (c === 10) out += '\\n';
    else if (c === 13) out += '\\r';
    else if (c === 9) out += '\\t';
    else if (c === 11) out += '\\v';
    else if (c < 0x20 || c === 0x7f) out += '\\x' + c.toString(16).padStart(2, '0');
    else if (c < 0x10000) out += '\\u' + c.toString(16).padStart(4, '0');
    else out += '\\U' + c.toString(16).padStart(8, '0');
  }
  return out + '"';
}

// goDuration is time.Duration.String for whole seconds.
function goDuration(secs) {
  if (secs < 60) return `${secs}s`;
  const h = Math.floor(secs / 3600);
  const m = Math.floor((secs % 3600) / 60);
  const s = secs % 60;
  return h > 0 ? `${h}h${m}m${s}s` : `${m}m${s}s`;
}

// fixed1 is %.1f: exact ties round to even, where toFixed rounds up.
function fixed1(x) {
  if (Number.isInteger(x * 4) && !Number.isInteger(x * 2)) {
    const lo = Math.floor(x * 10);
    return ((lo % 2 === 0 ? lo : lo + 1) / 10).toFixed(1);
  }
  return x.toFixed(1);
}

// ---------- checks the Go fake borrows from the real packages ----------

const ERR_HOSTNAME = 'the name must be 1-63 letters, digits or hyphens, and cannot start or end with a hyphen';

// validateHostname is system.ValidateHostname.
export function validateHostname(name) {
  if (name.length < 1 || utf8Len(name) > 63 || name[0] === '-' || name[name.length - 1] === '-' || !/^[a-z0-9-]+$/.test(name)) {
    return ERR_HOSTNAME;
  }
  if (name === 'localhost') return '"localhost" is reserved';
  return '';
}

const ENCODERS = ['vulkan', 'vaapi', 'software', 'nvenc'];
const GAMEPADS = ['auto', 'xone', 'xseries', 'x360', 'ds4', 'ds5', 'switch', 'generic'];

// validateSettings is sunshine.Settings.Validate.
function validateSettings(s) {
  if (!ENCODERS.includes(s.encoder)) return `encoder must be one of ${ENCODERS.join(', ')}`;
  if (s.bitrate_kbps_max < 0 || s.bitrate_kbps_max > 1000000) return 'bitrate_kbps_max must be between 0 (no limit) and 1000000';
  if (s.audio_sink !== '' && !/^[A-Za-z0-9_.:@+-]{1,255}$/.test(s.audio_sink)) return 'audio_sink is not a valid sink name';
  if (!GAMEPADS.includes(s.gamepad)) return `gamepad must be one of ${GAMEPADS.join(', ')}`;
  return '';
}

// validatePassword is auth.ValidatePassword.
function validatePassword(pw) {
  if (runeLen(pw) < 8 || utf8Len(pw) > 1024) return 'the password must be 8 to 1024 characters long';
  return '';
}

const validVersion = (v) => /^[0-9A-Za-z][0-9A-Za-z._-]{0,63}$/.test(v); // manifest.ValidVersion
const validChannel = (c) => /^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$/.test(c); // update.ValidChannel
const LIBRARY_FS = ['ext4', 'ext3', 'ext2', 'btrfs', 'xfs', 'f2fs', 'ntfs3'];
const libraryFS = (fs) => LIBRARY_FS.includes(fs === 'ntfs' ? 'ntfs3' : fs); // storage.LibraryFS

const isDigit = (c) => c >= '0' && c <= '9';
const isVersionSep = (c) => !/[0-9A-Za-z]/.test(c);

// compareVersions is boot.CompareVersions: runs of digits compare as
// numbers, runs of letters as text, and a number is newer than letters.
export function compareVersions(a, b) {
  const trim = (s) => {
    let i = 0;
    while (i < s.length && isVersionSep(s[i])) i++;
    return s.slice(i);
  };
  const run = (s) => {
    const digit = isDigit(s[0]);
    let i = 1;
    while (i < s.length && !isVersionSep(s[i]) && isDigit(s[i]) === digit) i++;
    return [s.slice(0, i), s.slice(i)];
  };
  const cmp = (x, y) => (x < y ? -1 : x > y ? 1 : 0);
  for (;;) {
    a = trim(a);
    b = trim(b);
    if (!a && !b) return 0;
    if (!a) return -1;
    if (!b) return 1;
    let [ra, restA] = run(a);
    let [rb, restB] = run(b);
    const da = isDigit(ra[0]);
    const db = isDigit(rb[0]);
    if (da && db) {
      ra = ra.replace(/^0+/, '');
      rb = rb.replace(/^0+/, '');
      if (ra.length !== rb.length) return ra.length < rb.length ? -1 : 1;
      const c = cmp(ra, rb);
      if (c) return c;
    } else if (da) {
      return 1;
    } else if (db) {
      return -1;
    } else {
      const c = cmp(ra, rb);
      if (c) return c;
    }
    a = restA;
    b = restB;
  }
}

// ---------- display modes (internal/display/edid) ----------

// CATALOGUE is edid.Catalogue: the modes every VaporOS EDID carries.
const CATALOGUE = [
  [1920, 1080, 60], [3840, 2160, 60], [2560, 1440, 60], [1920, 1080, 120], [2560, 1600, 60], [1280, 800, 60],
  [1920, 1200, 60], [1280, 720, 60], [2560, 1440, 120], [2560, 1600, 120], [1920, 1080, 144], [1920, 1200, 120],
  [1280, 800, 90], [1280, 720, 120], [3440, 1440, 60], [3440, 1440, 100], [3840, 2160, 30], [2796, 1290, 60],
  [2796, 1290, 120], [2556, 1179, 60], [2556, 1179, 120], [2732, 2048, 60],
];

const modeString = (m) => `${m.w}x${m.h}@${m.r}`;
const sameMode = (a, b) => a.w === b.w && a.h === b.h && a.r === b.r;
const inCatalogue = (m) => CATALOGUE.some(([w, h, r]) => w === m.w && h === m.h && r === m.r);

function atoi(s) {
  if (!/^[+-]?\d+$/.test(s)) return null;
  return Number(s);
}

function parseFloatGo(s) {
  if (/^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$/.test(s)) return Number(s);
  if (/^[+-]?(inf|infinity)$/i.test(s)) return s[0] === '-' ? -Infinity : Infinity;
  return NaN;
}

// parseMode is edid.ParseMode: {mode} or {error}.
export function parseMode(input) {
  const s = goTrim(String(input));
  const at = s.indexOf('@');
  const size = (at < 0 ? s : s.slice(0, at)).toLowerCase();
  const x = size.indexOf('x');
  if (x < 0) return { error: `mode ${goQuote(s)}: want WxH@R` };
  const w = atoi(size.slice(0, x));
  const h = atoi(size.slice(x + 1));
  if (w === null || h === null || w <= 0 || h <= 0) return { error: `mode ${goQuote(s)}: bad size` };
  let r = 60;
  if (at >= 0) {
    const f = parseFloatGo(s.slice(at + 1));
    if (!(f > 0) || f > 1000) return { error: `mode ${goQuote(s)}: bad refresh rate` };
    r = Math.round(f);
  }
  return { mode: { w, h, r } };
}

// checkMode is edid.Check, with CVT reduced blanking v2 (edid.CVTRB2).
export function checkMode(m) {
  const s = modeString(m);
  if (m.w === 4096 && m.h === 2160) return `${s}: 4096x2160 is never offered`;
  if (m.w < 320 || m.h < 200) return `${s}: too small`;
  if (m.w > 8192 || m.h > 8192) return `${s}: too large`;
  if (m.r < 24 || m.r > 240) return `${s}: refresh outside 24-240 Hz`;
  const den = Math.max(1000000 - 460 * m.r, 1);
  const vbi = Math.max(Math.trunc((460 * m.h * m.r) / den) + 1, 15);
  const htotal = m.w + 80;
  const clock = Math.trunc((m.r * (m.h + vbi) * htotal) / 1000);
  if (clock > 600000) return `${s}: needs a ${fixed1(clock / 1000)} MHz pixel clock (max 600 MHz)`;
  const line = clock / htotal;
  if (line < 15 || line > 400) return `${s}: line rate ${fixed1(line)} kHz outside 15-400 kHz`;
  return '';
}

function hasMode(list, m) {
  return list.some((v) => {
    const p = parseMode(asStr(v));
    return p.mode && sameMode(p.mode, m);
  });
}

// sortedModes orders modes as GET /display lists them: by area, then
// width, then refresh rate, largest first; each once.
function sortedModes(list) {
  const ms = [];
  for (const v of list) {
    const p = parseMode(asStr(v));
    if (p.mode && !ms.some((m) => sameMode(m, p.mode))) ms.push(p.mode);
  }
  ms.sort((a, b) => b.w * b.h - a.w * a.h || b.w - a.w || b.r - a.r);
  return ms.map(modeString);
}

// learnedModes is added plus every device's valid mode beyond the
// catalogue, once each, sorted (display.Manager.learnedModes).
function learnedModes(d) {
  const extra = asList(d.added).slice();
  for (const dev of asList(d.devices)) extra.push(asObj(dev).mode);
  const beyond = [];
  for (const v of extra) {
    const p = parseMode(asStr(v));
    if (p.mode && !inCatalogue(p.mode) && !checkMode(p.mode)) beyond.push(modeString(p.mode));
  }
  return sortedModes(beyond);
}

const listsEqual = (a, b) => a.length === b.length && a.every((v, i) => v === b[i]);

// ---------- screens (display/screens.go) ----------

// USER_KINDS are the kinds a person picks (display.UserKind).
const USER_KINDS = ['phone', 'handheld', 'tablet', 'laptop', 'monitor', 'tv'];
const ERR_NO_SCREEN = 'no such screen';
const ERR_BAD_KIND = 'kind must be auto, phone, handheld, tablet, laptop, monitor or tv';
const ERR_BAD_SIZE = 'size must be between 0.4 and 2.5';
const ERR_PAIR_KIND = 'kind must be phone, handheld, tablet, laptop, monitor or tv';

// screensAtRest is the list without the session's screen: no screen that
// cannot be told apart, and no size_min or size_max.
function screensAtRest(list) {
  const out = [];
  for (const v of list) {
    const sc = asObj(v);
    if (asStr(sc.id) === '') continue;
    delete sc.size_min;
    delete sc.size_max;
    out.push(v);
  }
  return out;
}

// screensStreamEnded is the display once no session runs: a screen that
// could not be told apart is gone, none has size bounds, and sizing Steam
// is idle (or off).
function screensStreamEnded(disp) {
  if (Array.isArray(disp.screens)) disp.screens = screensAtRest(disp.screens);
  if (typeof disp.steam_ui === 'string' && disp.steam_ui !== 'off') disp.steam_ui = 'idle';
}

// screenByID is the listed screen with id, null when there is none.
function screenByID(d, id) {
  if (id === '') return null;
  return asList(d.screens).find((v) => isObj(v) && asStr(v.id) === id) || null;
}

// ---------- SSH keys (system.NormalizeKeys over x/crypto/ssh) ----------

function b64decode(s) {
  if (s.length % 4 !== 0 || !/^[A-Za-z0-9+/]*={0,2}$/.test(s)) return null;
  let bin;
  try {
    bin = atob(s);
  } catch {
    return null;
  }
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

function b64encode(bytes) {
  let bin = '';
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin);
}

function wireReader(buf) {
  let off = 0;
  return {
    string() {
      if (off + 4 > buf.length) return null;
      const n = ((buf[off] << 24) | (buf[off + 1] << 16) | (buf[off + 2] << 8) | buf[off + 3]) >>> 0;
      if (off + 4 + n > buf.length) return null;
      const s = buf.subarray(off + 4, off + 4 + n);
      off += 4 + n;
      return s;
    },
    rest: () => buf.length - off,
  };
}

const latin1 = (b) => String.fromCharCode(...b);
const bigOf = (b) => (b.length ? BigInt('0x' + Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('')) : 0n);
const bitLen = (n) => (n === 0n ? 0 : n.toString(2).length);

function wireString(parts) {
  const bytes = [];
  for (const p of parts) {
    const b = typeof p === 'string' ? Array.from(p, (c) => c.charCodeAt(0)) : Array.from(p);
    bytes.push((b.length >>> 24) & 255, (b.length >>> 16) & 255, (b.length >>> 8) & 255, b.length & 255, ...b);
  }
  return new Uint8Array(bytes);
}

// mpint is the SSH encoding of a non-negative big integer.
function mpint(n) {
  if (n === 0n) return new Uint8Array(0);
  let hex = n.toString(16);
  if (hex.length % 2) hex = '0' + hex;
  const b = hex.match(/../g).map((x) => parseInt(x, 16));
  if (b[0] & 0x80) b.unshift(0);
  return new Uint8Array(b);
}

// The NIST curves' prime and b, for the point check of elliptic.Unmarshal.
const CURVES = {
  nistp256: {
    p: 2n ** 256n - 2n ** 224n + 2n ** 192n + 2n ** 96n - 1n,
    b: 0x5ac635d8aa3a93e7b3ebbd55769886bc651d06b0cc53b0f63bce3c3e27d2604bn,
    len: 32,
  },
  nistp384: {
    p: 2n ** 384n - 2n ** 128n - 2n ** 96n + 2n ** 32n - 1n,
    b: 0xb3312fa7e23ee7e4988e056be3f82d19181d9c6efe8141120314088f5013875ac656398d8a2ed19d2a85c8edd3ec2aefn,
    len: 48,
  },
  nistp521: {
    p: 2n ** 521n - 1n,
    b: 0x0051953eb9618e1c9a1f929a21a0b68540eea2da725b99b315f3b8b489918ef109e156193951ec7e937b1652c0bd3bb1bf073573df883d2c34f1ef451fd46b503f00n,
    len: 66,
  },
};

function onCurve(curve, point) {
  const c = CURVES[curve];
  if (point.length !== 1 + 2 * c.len || point[0] !== 4) return false;
  const x = bigOf(point.subarray(1, 1 + c.len));
  const y = bigOf(point.subarray(1 + c.len));
  if (x >= c.p || y >= c.p) return false;
  const mod = (n) => ((n % c.p) + c.p) % c.p;
  return mod(y * y) === mod(x * x * x - 3n * x + c.b);
}

// parsePublicKey is ssh.ParsePublicKey for the key types sshd takes (no
// certificates): {type, blob (re-marshalled), bits?} or null.
function parsePublicKey(buf) {
  const r = wireReader(buf);
  const algo = r.string();
  if (!algo) return null;
  const name = latin1(algo);
  let key = null;
  switch (name) {
    case 'ssh-rsa': {
      const e = r.string();
      const n = r.string();
      if (!e || !n || (e.length && e[0] & 0x80) || (n.length && n[0] & 0x80)) return null;
      const ev = bigOf(e);
      if (bitLen(ev) > 24 || ev < 3n || ev % 2n === 0n) return null;
      const nv = bigOf(n);
      key = { type: name, blob: wireString([name, mpint(ev), mpint(nv)]), bits: bitLen(nv) };
      break;
    }
    case 'ecdsa-sha2-nistp256':
    case 'ecdsa-sha2-nistp384':
    case 'ecdsa-sha2-nistp521':
    case 'sk-ecdsa-sha2-nistp256@openssh.com': {
      const sk = name.startsWith('sk-');
      const curve = r.string();
      const point = r.string();
      const app = sk ? r.string() : new Uint8Array(0);
      if (!curve || !point || !app) return null;
      const cv = latin1(curve);
      if (!CURVES[cv] || (sk && cv !== 'nistp256') || !onCurve(cv, point)) return null;
      const type = sk ? name : `ecdsa-sha2-${cv}`;
      key = { type, blob: wireString(sk ? [type, cv, point, app] : [type, cv, point]) };
      break;
    }
    case 'ssh-ed25519':
    case 'sk-ssh-ed25519@openssh.com': {
      const sk = name.startsWith('sk-');
      const k = r.string();
      const app = sk ? r.string() : new Uint8Array(0);
      if (!k || !app || k.length !== 32) return null;
      key = { type: name, blob: wireString(sk ? [name, k, app] : [name, k]) };
      break;
    }
    default:
      return null;
  }
  return r.rest() === 0 ? key : null;
}

const firstSpace = (s) => {
  const a = s.indexOf(' ');
  const b = s.indexOf('\t');
  return a < 0 ? b : b < 0 ? a : Math.min(a, b);
};

// keyField is ssh's parseAuthorizedKey: base64 and an optional comment.
function keyField(s) {
  s = goTrim(s);
  let i = firstSpace(s);
  if (i < 0) i = s.length;
  const blob = b64decode(s.slice(0, i));
  const key = blob && parsePublicKey(blob);
  return key ? { key, comment: goTrim(s.slice(i)) } : null;
}

// authorizedKey is ssh.ParseAuthorizedKey on one line: {key, comment,
// options} or null. The declared type must be the blob's, as in sshd.
function authorizedKey(line) {
  const s = goTrim(line);
  if (!s || s[0] === '#') return null;
  let i = firstSpace(s);
  if (i < 0) return null;
  const direct = keyField(s.slice(i));
  if (direct && direct.key.type === s.slice(0, i)) return { ...direct, options: [] };
  // No key type recognised: maybe an options field comes first.
  const options = [];
  let inQuote = false;
  let start = 0;
  let broke = false;
  for (i = 0; i < s.length; i++) {
    const b = s[i];
    const isEnd = !inQuote && (b === ' ' || b === '\t');
    if ((b === ',' && !inQuote) || isEnd) {
      if (i - start > 0) options.push(s.slice(start, i));
      start = i + 1;
    }
    if (isEnd) {
      broke = true;
      break;
    }
    if (b === '"' && (i === 0 || s[i - 1] !== '\\')) inQuote = !inQuote;
  }
  if (!broke) i = s.length - 1;
  while (i < s.length && (s[i] === ' ' || s[i] === '\t')) i++;
  if (i === s.length) return null;
  const rest = s.slice(i);
  const j = firstSpace(rest);
  if (j < 0) return null;
  const withOptions = keyField(rest.slice(j));
  return withOptions && withOptions.key.type === rest.slice(0, j) ? { ...withOptions, options } : null;
}

// cleanComment keeps a key comment printable, on one line and at most 200
// bytes long.
function cleanComment(c) {
  c = Array.from(c, (ch) => (PRINT_RE.test(ch) ? ch : ' ')).join('');
  c = goFields(c).join(' ');
  const bytes = new TextEncoder().encode(c);
  if (bytes.length <= 200) return c;
  let end = 200;
  while (end > 0 && (bytes[end] & 0xc0) === 0x80) end--;
  return new TextDecoder().decode(bytes.subarray(0, end));
}

// normalizeKeys is system.NormalizeKeys: {keys} or {error}.
export function normalizeKeys(input) {
  const out = [];
  const seen = new Set();
  for (let i = 0; i < input.length; i++) {
    const k = goTrim(asStr(input[i]));
    if (!k) continue;
    const n = i + 1;
    if (/[\r\n\0]/.test(k)) return { error: `key ${n}: one key per entry, on a single line` };
    if (goFields(k)[0] === 'ssh-dss') return { error: `key ${n}: DSA keys are no longer accepted by sshd; use ed25519` };
    const parsed = authorizedKey(k);
    if (!parsed) {
      return { error: `key ${n} is not an OpenSSH public key (it should start with ssh-ed25519, ecdsa-sha2-… or ssh-rsa)` };
    }
    if (parsed.options.length) return { error: `key ${n}: authorized_keys options are not supported` };
    if (parsed.key.type === 'ssh-rsa' && parsed.key.bits < 2048) return { error: `key ${n}: RSA keys need at least 2048 bits` };
    let line = `${parsed.key.type} ${b64encode(parsed.key.blob)}`;
    if (seen.has(line)) continue;
    seen.add(line);
    const c = cleanComment(parsed.comment);
    if (c) line += ' ' + c;
    out.push(line);
  }
  if (out.length > 64) return { error: 'at most 64 keys' };
  return { keys: out };
}

// ---------- request bodies (api.ReadJSON) ----------

const GO_TYPES = { string: 'string', bool: 'bool', int: 'int', float: 'float64', strings: '[]string', object: 'map[string]interface {}', files: '[]userapps.File' };

// fileOf is one element of a 'files' field (userapps.File), or null when
// a value has the wrong type; keys match case-insensitively.
function fileOf(f) {
  if (f === null) return { path: '', size: 0 };
  if (!isObj(f)) return null;
  const out = { path: '', size: 0 };
  for (const [k, v] of Object.entries(f)) {
    const key = k.toLowerCase();
    if (v === null || (key !== 'path' && key !== 'size')) continue;
    if (key === 'path' && typeof v !== 'string') return null;
    if (key === 'size' && !(Number.isInteger(v) && Math.abs(v) < 2 ** 63)) return null;
    out[key] = v;
  }
  return out;
}

function jsonKind(v) {
  if (Array.isArray(v)) return 'array';
  if (v === null) return 'null';
  return typeof v === 'object' ? 'object' : typeof v;
}

// readJSON decodes body into the fields of spec ({name: 'string' | 'bool' |
// 'int' | 'float' | 'strings' | 'object' | 'files'}) the way encoding/json fills a struct: names match
// case-insensitively, null leaves a field alone, and a value of the wrong
// type fails. Absent fields are undefined. {v} or {error, eof}.
function readJSON(body, spec) {
  const text = body == null ? '' : body instanceof Uint8Array ? new TextDecoder().decode(body) : String(body);
  if (!goTrim(text)) return { error: 'bad request body: EOF', eof: true };
  let data;
  try {
    data = JSON.parse(text);
  } catch {
    return { error: 'bad request body: invalid character in the JSON body' };
  }
  const v = {};
  if (data === null) return { v };
  if (!isObj(data)) return { error: `bad request body: json: cannot unmarshal ${jsonKind(data)} into Go value of type struct` };
  const names = Object.keys(spec);
  let bad = '';
  for (const [key, val] of Object.entries(data)) {
    const field = names.includes(key) ? key : names.find((n) => n.toLowerCase() === key.toLowerCase());
    if (!field || val === null) continue;
    const t = spec[field];
    const ok =
      (t === 'string' && typeof val === 'string') ||
      (t === 'bool' && typeof val === 'boolean') ||
      (t === 'int' && Number.isInteger(val)) ||
      (t === 'float' && typeof val === 'number' && Number.isFinite(val)) ||
      (t === 'strings' && Array.isArray(val) && val.every((x) => x === null || typeof x === 'string')) ||
      (t === 'object' && isObj(val)) ||
      (t === 'files' && Array.isArray(val) && val.every((f) => fileOf(f) !== null));
    if (!ok) {
      bad ||= `bad request body: json: cannot unmarshal ${jsonKind(val)} into Go struct field .${key} of type ${GO_TYPES[t]}`;
      continue;
    }
    v[field] = t === 'strings' ? val.map((x) => x ?? '') : t === 'files' ? val.map(fileOf) : val;
  }
  return bad ? { error: bad } : { v };
}

// ---------- responses ----------

const SECURITY = {
  'content-security-policy': "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'",
  'x-content-type-options': 'nosniff',
  'referrer-policy': 'same-origin',
  'x-frame-options': 'DENY',
};

// An answer is {status, headers, body}; a handler returns one, or a value
// that is answered as JSON with 200.
const ANSWER = Symbol('answer');

function rawAnswer(status, headers, body) {
  return { [ANSWER]: true, status, headers: { ...SECURITY, ...headers }, body };
}

function jsonAnswer(status, v, extra = {}) {
  return rawAnswer(status, { 'content-type': 'application/json', 'cache-control': 'no-store', ...extra }, JSON.stringify(v) + '\n');
}

const isAnswer = (v) => isObj(v) && v[ANSWER] === true;

const errorAnswer = (status, msg, extra) => jsonAnswer(status, { error: goTrim(msg) }, extra);

// ---------- the idle policy and the update stage (devserver_power/update) ----------

const POWER_INTERVAL = 15000; // power.interval
const WEB_WINDOW = 5 * 60000; // power.webActivityWindow
const MAX_KEEP_AWAKE = 7 * 24 * 60; // minutes, power.maxKeepAwake
const PROFILES = ['power-saver', 'balanced', 'performance']; // power.knownProfiles
const WEB_REASON = 'web UI in use';
const HEARTBEAT = 15000; // the event stream's heartbeat

const UPDATE_STATE_KEYS = ['booted', 'staged', 'failed', 'available', 'checked', 'last_error', 'held'];

// STAGE_PHASES are Stage's phases, the share of the overall percent each
// covers, the bytes each counts (0: the image's size) and how long the
// fake takes for it.
const STAGE_PHASES = [
  { name: 'download', from: 0, to: 2, bytes: 64000000, took: 1000 },
  { name: 'write', from: 2, to: 80, bytes: 0, took: 8000 },
  { name: 'verify', from: 80, to: 98, bytes: 0, took: 3000 },
  { name: 'install', from: 98, to: 100, bytes: 64000000, took: 500 },
];
const STAGE_TICK = 250;

const ERR_ON_TRIAL = 'the running version is still on trial; try again once it has fully started';
const ERR_ROLLBACK_PENDING = 'the other slot starts next; restart first';
const ERR_FAILED_BEFORE = 'this version failed to start before';
const ERR_BUSY = 'another update is in progress';

// REALISTIC is how long the slow calls take on a real box (setSlow); other
// calls then take 80 ms.
const REALISTIC = {
  'GET /sunshine': 1200,
  'POST /sunshine/pair': 2500,
  'GET /sunshine/clients': 400,
  'GET /storage': 900,
  'POST /storage/libraries': 1500,
  'GET /power': 800,
  'POST /update/check': 4000,
  'GET /install/probe': 2500,
};

// ---------- the engine ----------

// clocks: real (the demo) or virtual (the vectors; time moves with advance).
function realClock() {
  return { now: () => Date.now(), virtual: false };
}

export function virtualClock(start = Date.now()) {
  let t = start;
  return { now: () => t, set: (x) => (t = x), virtual: true };
}

function randomBytes(n) {
  const b = new Uint8Array(n);
  globalThis.crypto.getRandomValues(b);
  return b;
}

const hex = (b) => Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
const b64url = (b) => b64encode(b).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');

// createEngine makes an engine over fixtures ({base, presets, scripts}, as
// fixtures.js exports them). opts: preset (default idle), clock (the real
// one by default; virtualClock() moves only with advance), restore (a
// save(), from an earlier page), slow (realistic latency), random (n →
// Uint8Array). The demo's runtime then calls signIn() and installs
// transport(engine); watch(), publish(), runScript(), setDown(),
// loadPreset() and state() are the dev server's /__dev controls.
export function createEngine(fixtures, opts = {}) {
  return new Engine(fixtures, opts);
}

export class Engine {
  constructor(fixtures, opts = {}) {
    this.fx = fixtures;
    this.clock = opts.clock || realClock();
    this.random = opts.random || randomBytes;
    this.watchers = new Set();
    this.streams = new Set(); // open event streams (never saved)
    this.timer = 0;
    this.taskAt = null;
    if (opts.restore) {
      this.s = clone(opts.restore);
    } else {
      this.s = {
        v: 1,
        preset: '',
        slow: !!opts.slow,
        auth: { admin: true, password: DEV_PASSWORD }, // auth.json
        sessions: {}, // sessions.json: token → {csrf}
        client: { cookies: {} }, // the demo's one browser (transport)
        down: false,
        boot: null, // what a woken box boots with
        world: null, // this boot of the box
        worldSeq: 0,
        tasks: [], // [{seq, at, kind, world, data}], in time order
        taskSeq: 0,
      };
      this.loadPreset(opts.preset || 'idle');
    }
    this.arm();
  }

  now() {
    return this.taskAt ?? this.clock.now();
  }

  get w() {
    return this.s.world;
  }

  // ---------- tasks ----------

  schedule(kind, delay, data = {}, scope = 'world') {
    const t = { seq: ++this.s.taskSeq, at: this.now() + delay, kind, world: scope === 'world' ? this.w.id : 0, data };
    const i = this.s.tasks.findIndex((x) => x.at > t.at);
    if (i < 0) this.s.tasks.push(t);
    else this.s.tasks.splice(i, 0, t);
    this.arm();
    return t;
  }

  cancelTasks(fn) {
    this.s.tasks = this.s.tasks.filter((t) => !fn(t));
  }

  runTask(t) {
    if (t.world && (!this.w || t.world !== this.w.id || this.s.down)) return;
    this.taskAt = t.at;
    try {
      TASKS[t.kind](this, t.data, t);
    } finally {
      this.taskAt = null;
    }
  }

  // advance moves a virtual clock on by ms, running each task at its time.
  advance(ms) {
    const end = this.clock.now() + ms;
    for (;;) {
      const t = this.s.tasks[0];
      if (!t || t.at > end) break;
      this.s.tasks.shift();
      if (this.clock.set) this.clock.set(Math.max(t.at, this.clock.now()));
      this.runTask(t);
    }
    if (this.clock.set) this.clock.set(Math.max(end, this.clock.now()));
  }

  // nextTask is when the next task runs (Infinity: none).
  nextTask() {
    return this.s.tasks.length ? this.s.tasks[0].at : Infinity;
  }

  // pump runs every task that is due (on a real clock, late ones in order
  // at their own times: a page that comes back catches up).
  pump() {
    if (this.clock.virtual) return;
    const now = this.clock.now();
    while (this.s.tasks.length && this.s.tasks[0].at <= now) this.runTask(this.s.tasks.shift());
    this.arm();
  }

  arm() {
    if (this.clock.virtual || typeof setTimeout !== 'function') return;
    clearTimeout(this.timer);
    this.timer = 0;
    if (!this.s.tasks.length) return;
    const wait = Math.max(0, Math.min(this.s.tasks[0].at - this.clock.now(), 2 ** 31 - 1));
    this.timer = setTimeout(() => this.pump(), wait);
  }

  // stop drops the real timer (the engine can be restored later).
  stop() {
    clearTimeout(this.timer);
    this.timer = 0;
  }

  save() {
    return clone(this.s);
  }

  // ---------- watchers (the demo's page and its parent) ----------

  // watch calls fn with {type: 'event', topic, data} for every event,
  // {type: 'down'} and {type: 'up'}; it returns the unwatch function.
  watch(fn) {
    this.watchers.add(fn);
    return () => this.watchers.delete(fn);
  }

  tell(msg) {
    for (const fn of this.watchers) {
      try {
        fn(msg);
      } catch (e) {
        console.error('demo engine watcher:', e);
      }
    }
  }

  // ---------- the box: presets, boots, restarts (devserver_test.go) ----------

  presetDocs(p, now) {
    const docs = {};
    for (const [name, v] of Object.entries(this.fx.base)) docs[name] = clone(v);
    for (const [name, patch] of Object.entries(p.patch || {})) docs[name] = mergePatch(docs[name], resolveTimes(clone(patch), now));
    for (const name of Object.keys(docs)) docs[name] = resolveTimes(docs[name], now);
    return docs;
  }

  // loadPreset resets everything to base plus the preset.
  loadPreset(name) {
    const p = this.fx.presets[name];
    if (!p) throw new Error(`no preset ${name}`);
    const docs = this.presetDocs(p, this.now());
    if (p.auth === 'first-run') this.s.auth = { admin: false, password: '' };
    else this.s.auth = { admin: true, password: DEV_PASSWORD };
    if (p.auth === 'signed-out') this.s.sessions = {};
    this.cancelTasks((t) => t.kind === 'script' || t.kind === 'wake');
    this.endWorld();
    this.s.preset = name;
    this.s.down = false;
    this.s.boot = null;
    this.bootWorld(p, docs, p.mode === 'installer', true);
    this.tell({ type: 'preset', name });
  }

  // bootWorld starts a boot of the box (newWorld): a new api core with an
  // empty event hub, and the fake services on docs.
  bootWorld(p, docs, installer, fresh) {
    const now = this.now();
    const setupCode = installer || !this.s.auth.admin ? DEV_SETUP_CODE : '';
    this.s.world = {
      id: ++this.s.worldSeq,
      installer,
      waived: installer && !!p.headless,
      setupCode,
      version: asStr(asObj(docs.update).booted) || 'dev',
      docs,
      errs: clone(p.errors || {}),
      lat: clone(p.latency || {}),
      webActivity: asObj(p.sim).web_activity !== false,
      trial: !!asObj(p.sim).trial,
      installFail: asStr(asObj(p.sim).install_fail),
      booted: now - asNum(asObj(docs.system).uptime_s) * 1000,
      lastTouch: 0,
      idleSince: now - asNum(asObj(p.sim).idle_seconds) * 1000,
      powerSent: '',
      restMode: clone(asObj(docs.display).current ?? null),
      stream: null, // the running session's session.begin, screen and all (GET /status stream)
      guessFrom: {}, // screen id → the kind_from of its guess (autoScreen)
      sizeRanges: clone(asObj(asObj(p.sim).size_ranges)), // screen id → [size_min, size_max] while it streams
      resumed: false, // steam_ui was resumed when display.ui_scaling went off (scaling)
      stage: null,
      installing: false,
      installed: null,
      appsGone: {}, // apps removed this boot: their chunks answer 410
      last: {}, // the hub's last event of each state topic: topic → JSON
      limits: { login: {}, setup: {} },
    };
    if (!installer) {
      // vosd publishes pairing.state once its first poll of Sunshine is done.
      this.schedule('first-pairing', 1000);
      this.schedule('power-tick', POWER_INTERVAL);
      resumeExtInstalls(this);
      resumeApps(this);
      const st = asObj(p.sim).stage;
      if (st) this.startStage('', st);
    }
    this.schedule('heartbeat', HEARTBEAT);
    if (fresh) for (const [topic, data] of p.events || []) this.publishRaw(topic, data);
    this.tell({ type: 'up' });
  }

  // endWorld ends this boot: its streams close and its tasks stop.
  endWorld() {
    const w = this.w;
    if (!w) return;
    this.cancelTasks((t) => t.world === w.id);
    for (const st of Array.from(this.streams)) if (st.world === w.id) st.end();
  }

  // settle publishes the first pairing.state now instead of a second
  // after the boot (the vectors' start; a no-op once one is published).
  settle() {
    if (this.w && !this.s.down && !this.w.installer) this.firstPairingState();
  }

  // goDown takes the box down with what it boots with next: for ms, or
  // until woken when ms < 0.
  goDown(ms, boot) {
    if (this.s.down) return;
    this.s.down = true;
    this.s.boot = boot;
    this.cancelTasks((t) => t.kind === 'wake');
    if (ms >= 0) this.schedule('wake', ms, {}, 'server');
    this.endWorld();
    this.tell({ type: 'down' });
  }

  // wake boots the box again with the state it went down with.
  wake() {
    if (!this.s.down) return;
    const b = this.s.boot;
    this.cancelTasks((t) => t.kind === 'wake');
    if (b.preset) this.s.preset = b.preset;
    const p = this.fx.presets[this.s.preset];
    if (b.password) this.s.auth = { admin: true, password: b.password };
    this.s.down = false;
    this.s.boot = null;
    this.bootWorld(p, b.docs, b.installer, false);
    this.w.errs = clone(b.errs);
  }

  // setDown restarts (seconds > 0), wakes (0) or powers off (< 0).
  setDown(seconds) {
    if (seconds === 0) {
      this.wake();
      return;
    }
    if (this.s.down) return;
    this.goDown(seconds < 0 ? -1 : seconds * 1000, this.bootState(null));
  }

  // bootState is what the box boots with next: the documents as they are,
  // with a fresh uptime and nothing running, into next_boot.
  bootState(change) {
    const w = this.w;
    const docs = clone(w.docs);
    asObj(docs.system).uptime_s = 0;
    const up = docs.update || (docs.update = {});
    up.busy = false;
    up.progress = null;
    const sun = docs.sunshine || (docs.sunshine = {});
    const disp = docs.display || (docs.display = {});
    if (sun.streaming === true) {
      sun.streaming = false;
      sun.session = null;
      disp.state = 'welcome';
      disp.current = clone(w.restMode);
      screensStreamEnded(disp);
    }
    disp.reboot_needed = false;
    sun.pairings = [];
    sun.pending_pairing = false;
    if (!w.installer) {
      bootNext(docs);
      bootExtensions(docs);
      bootApps(docs);
    }
    if (change) change(docs);
    return { docs, errs: clone(w.errs), installer: w.installer, preset: '', password: '' };
  }

  // restart answers first, then takes the box down a second later for ms
  // (or until woken when ms < 0), as system.handlePower does; boot, when
  // given, is the system it starts instead of this one.
  restart(ms, boot = null) {
    this.schedule('restart', 1000, { ms, boot });
  }

  // runScript runs fixtures/scripts/<name> on the clock (POST /__dev/script).
  runScript(name) {
    const s = this.fx.scripts[name];
    if (!s) throw new Error(`no script ${name}`);
    if (!s.steps.length) return;
    this.schedule('script', s.steps[0].after || 0, { name, i: 0, preset: this.s.preset }, 'server');
  }

  // scriptStep is one step of a script: a reset, a restart or wake, then
  // its patch and events (skipped while the box is down).
  scriptStep(st, preset) {
    if (st.reset) {
      this.loadPreset(preset);
      return false;
    }
    if (st.down !== undefined && st.down !== null) this.setDown(st.down);
    if (!this.s.down) this.applyStep(st);
    return true;
  }

  // applyStep applies a patch (and update.state when it patches the
  // update) and publishes events.
  applyStep(st) {
    const docs = this.w.docs;
    for (const [name, patch] of Object.entries(st.patch || {})) {
      docs[name] = mergePatch(docs[name], resolveTimes(clone(patch), this.now()));
    }
    if (st.patch && has(st.patch, 'update')) this.emit('update.state', this.updateState());
    for (const [topic, data] of st.events || []) this.publishRaw(topic, data);
  }

  // publish is POST /__dev/event: the services follow it, then it is
  // published. False while the box is down.
  publish(topic, data = {}) {
    if (this.s.down || !topic) return false;
    this.publishRaw(topic, data);
    return true;
  }

  setSlow(on) {
    this.s.slow = !!on;
  }

  // state is GET /__dev/state.
  state() {
    const st = {
      preset: this.s.preset,
      presets: Object.keys(this.fx.presets).sort(),
      scripts: Object.keys(this.fx.scripts).sort(),
      down: this.s.down,
      latency: this.s.slow,
    };
    if (!this.s.down) {
      st.installer = this.w.installer;
      st.docs = clone(this.w.docs);
    }
    return st;
  }

  // ---------- the event hub (internal/events) ----------

  publishRaw(topic, data) {
    this.emit(topic, resolveTimes(clone(data === undefined ? null : data), this.now()));
  }

  // emit lets the services follow an event, then publishes it.
  emit(topic, data) {
    this.follow(topic, data);
    this.hubPublish(topic, data);
  }

  hubPublish(topic, data) {
    const w = this.w;
    const json = JSON.stringify(data === undefined ? null : data);
    if (topic !== 'system.message' && topic !== 'pairing.pending') w.last[topic] = json;
    if (topic === 'session.begin') delete w.last['session.end'];
    if (topic === 'session.end') delete w.last['session.begin'];
    for (const st of Array.from(this.streams)) if (st.world === w.id) st.send(topic, json);
    this.tell({ type: 'event', topic, data: JSON.parse(json) });
  }

  // replay is the hub's last event of each state topic, sorted by topic.
  replay() {
    return Object.keys(this.w.last)
      .sort()
      .map((topic) => ({ topic, data: this.w.last[topic] }));
  }

  doc(name) {
    const docs = this.w.docs;
    if (!isObj(docs[name])) docs[name] = {};
    return docs[name];
  }

  // follow is what the real services do when an event is published. A
  // session.begin's screen is the display's alone: GET /status stream keeps
  // the whole payload, Sunshine's session never has it, and GET /display
  // screens takes it as the display's scaler would (screenBegin).
  follow(topic, data) {
    const m = asObj(data);
    const sun = this.doc('sunshine');
    const disp = this.doc('display');
    switch (topic) {
      case 'session.begin': {
        const stream = clone(m);
        if (!asStr(stream.since)) stream.since = rfc3339(this.now());
        const sess = { ...stream };
        delete sess.screen;
        if (disp.state !== 'streaming') this.w.restMode = clone(disp.current ?? null);
        this.w.stream = stream;
        sun.streaming = true;
        sun.session = sess;
        disp.state = 'streaming';
        if (asStr(m.mode)) disp.current = m.mode;
        this.rememberDevice(asStr(m.client), asStr(m.mode), m.hdr === true);
        this.screenBegin(stream);
        appsSteamStarted(this); // the session starts Steam, and prepare adds the pending tiles
        this.powerCheck(this.now(), false);
        break;
      }
      case 'session.end':
        this.w.stream = null;
        this.w.resumed = false;
        sun.streaming = false;
        sun.session = null;
        disp.state = asList(disp.connectors).some((c) => asObj(c).physical === true) ? 'welcome' : 'none';
        disp.current = clone(this.w.restMode);
        screensStreamEnded(disp);
        this.powerCheck(this.now(), false);
        break;
      case 'pairing.state': {
        const ps = Array.isArray(m.pairings) ? m.pairings : [];
        sun.pairings = clone(ps);
        sun.pending_pairing = ps.length > 0;
        break;
      }
      case 'sunshine.state':
        sun.running = m.running === true;
        break;
      case 'update.state': {
        const up = this.doc('update');
        for (const k of UPDATE_STATE_KEYS) {
          delete up[k];
          if (has(m, k)) up[k] = clone(m[k]);
        }
        break;
      }
    }
  }

  // rememberDevice records a client's last mode, newest first.
  rememberDevice(name, mode, hdr) {
    if (!name || !mode) return;
    const disp = this.doc('display');
    const devs = [{ name, mode, hdr, last_seen: rfc3339(this.now()) }];
    for (const d of asList(disp.devices)) if (asStr(asObj(d).name) !== name) devs.push(d);
    disp.devices = devs;
  }

  firstPairingState() {
    if (has(this.w.last, 'pairing.state')) return;
    this.emit('pairing.state', { pairings: this.sunshineAnswer().pairings });
  }

  // ---------- HTTP ----------

  // latency is how long a request waits before it is answered.
  latency(method, path) {
    if (this.s.down || !this.w) return 0;
    const route = this.route(method.toUpperCase(), path.split('?')[0].slice(PREFIX.length));
    if (!route || !route.fake) return 0;
    const key = `${route.method} ${route.path}`;
    if (has(this.w.lat, key)) return this.w.lat[key];
    return this.s.slow ? REALISTIC[key] ?? 80 : 0;
  }

  // handle answers one request: {method, path (with the query), headers,
  // body} → {status, headers, body}, or null while the box is down (the
  // connection drops). Headers are matched case-insensitively.
  handle(req) {
    this.pump();
    if (this.s.down) return null;
    const method = String(req.method || 'GET').toUpperCase();
    const url = new URL(req.path, 'http://vapor.local');
    const headers = {};
    for (const [k, v] of Object.entries(req.headers || {})) headers[k.toLowerCase()] = String(v);
    const r = { method, path: url.pathname, query: url.searchParams, headers, body: req.body, cookies: parseCookies(headers.cookie) };
    if (!url.pathname.startsWith(PREFIX + '/')) return rawAnswer(404, { 'content-type': 'text/plain; charset=utf-8' }, '404 page not found\n');
    r.rest = url.pathname.slice(PREFIX.length);
    // A write from another page is refused (middleware.go sameOrigin).
    if (method !== 'GET' && method !== 'HEAD' && headers.origin && headers.host) {
      let same = false;
      try {
        same = new URL(headers.origin).host === headers.host;
      } catch {
        same = false;
      }
      if (!same) return errorAnswer(403, 'cross-origin request refused');
    }
    const route = this.route(method, r.rest);
    if (!route) return this.noRoute(r);
    r.params = route.params;
    const res = { cookies: [] };
    const denied = this.guard(route.access, r, res);
    if (denied) return withCookies(denied, res.cookies);
    if (route.fake) {
      const e = this.w.errs[`${route.method} ${route.path}`];
      if (e) return withCookies(errorAnswer(e[0], String(e[1])), res.cookies);
    }
    let out = route.h.call(this, r, res);
    if (!isAnswer(out)) out = jsonAnswer(200, out);
    return withCookies(out, res.cookies);
  }

  routes() {
    return this.w.installer ? ROUTES_INSTALLER : ROUTES_OS;
  }

  route(method, rest) {
    const m = method === 'HEAD' ? 'GET' : method;
    for (const rt of this.routes()) {
      if (rt.method !== m) continue;
      const params = matchPath(rt.path, rest);
      if (params) return { ...rt, params };
    }
    return null;
  }

  // noRoute is 405 when the path exists for another method, else 404.
  noRoute(r) {
    const allow = [];
    for (const rt of this.routes()) {
      if (matchLoose(rt.path, r.rest)) {
        allow.push(rt.method);
        if (rt.method === 'GET') allow.push('HEAD');
      }
    }
    if (allow.length) return errorAnswer(405, `method ${r.method} not allowed`, { allow: allow.join(', ') });
    return errorAnswer(404, 'no such API endpoint');
  }

  // ---------- the core's access control (middleware.go, setup.go) ----------

  // session is the request's live session, or null (a stale cookie is
  // cleared).
  session(r, res) {
    const token = r.cookies.vos_session;
    if (!token) return null;
    const rec = this.s.sessions[token];
    if (!rec) {
      if (res) res.cookies.push(clearCookie('vos_session'));
      return null;
    }
    return { token, csrf: rec.csrf };
  }

  startSession(res) {
    const tokens = Object.keys(this.s.sessions);
    while (tokens.length >= 32) delete this.s.sessions[tokens.shift()];
    const token = b64url(this.random(32));
    const csrf = b64url(this.random(32));
    this.s.sessions[token] = { csrf };
    if (res) res.cookies.push(`vos_session=${token}; Path=/; Max-Age=2592000; HttpOnly; SameSite=Strict`);
    return { token, csrf };
  }

  // signIn gives the demo's browser a session, as signing in does (without
  // counting as activity).
  signIn() {
    const s = this.startSession(null);
    this.s.client.cookies.vos_session = s.token;
    return s;
  }

  guard(access, r, res) {
    switch (access) {
      case PUBLIC:
        return null;
      case AUTHED: {
        const info = this.session(r, res);
        if (!info) return errorAnswer(401, 'login required');
        if (r.method !== 'GET' && r.method !== 'HEAD' && r.headers['x-vos-csrf'] !== info.csrf) {
          return errorAnswer(403, 'missing or invalid CSRF token');
        }
        r.session = info;
        this.touchUnlessPassive(r);
        return null;
      }
      case SETUP:
        return this.requireSetup(r, res);
      case AUTHED_OR_SETUP: {
        const info = this.session(r, res);
        if (info) {
          r.session = info;
          this.touchUnlessPassive(r);
          return null;
        }
        return this.requireSetup(r, res);
      }
    }
    return errorAnswer(403, 'forbidden');
  }

  requireSetup(r, res) {
    const c = this.checkSetup(r);
    if (c.res === 'ok') {
      this.touchUnlessPassive(r);
      return null;
    }
    if (c.res === 'limited') return tooMany(c.retry);
    if (c.res === 'wrong') {
      if (c.fromCookie) res.cookies.push(clearCookie('vos_setup'));
      return errorAnswer(403, 'wrong or expired setup code');
    }
    return errorAnswer(403, 'setup code required');
  }

  checkSetup(r) {
    const w = this.w;
    if (w.waived) return { res: 'ok' };
    let given = r.headers['x-vos-setup'] || '';
    let fromCookie = false;
    if (!given && r.cookies.vos_setup) {
      given = r.cookies.vos_setup;
      fromCookie = true;
    }
    if (!given) return { res: 'none' };
    if (!w.setupCode) return { res: 'wrong', fromCookie };
    const lim = limitCheck(w.limits.setup, this.now());
    if (lim) return { res: 'limited', retry: lim, fromCookie };
    if (codesEqual(given, w.setupCode)) return { res: 'ok', fromCookie };
    limitFail(w.limits.setup, this.now());
    return { res: 'wrong', fromCookie };
  }

  touchUnlessPassive(r) {
    if (r.headers['x-vos-passive'] === '1' || r.query.get('passive') === '1') return;
    this.touch();
  }

  // touch is the api's activity hook: a signed-in request that is not
  // passive keeps the box busy for five minutes.
  touch() {
    const w = this.w;
    if (w.installer || !w.webActivity) return;
    w.lastTouch = this.now();
    this.powerCheck(this.now(), false);
  }

  // checkPassword is the core's password check under the login limit:
  // null when right, else the answer.
  checkPassword(password, wrongStatus, wrongMsg) {
    const lim = this.w.limits.login;
    const now = this.now();
    const locked = limitCheck(lim, now);
    if (locked) return tooMany(locked);
    if (!this.s.auth.admin) return errorAnswer(409, 'no admin password is set yet; finish setup first');
    if (password !== this.s.auth.password) {
      limitFail(lim, now);
      return errorAnswer(wrongStatus, wrongMsg);
    }
    limitReset(lim);
    return null;
  }

  // ---------- event streams ----------

  // openStream is GET /events: the answer when refused (or null while the
  // box is down), else a stream {replay, onevent, onend, close}.
  openStream(req) {
    this.pump();
    if (this.s.down) return null;
    const headers = {};
    for (const [k, v] of Object.entries(req.headers || {})) headers[k.toLowerCase()] = String(v);
    const url = new URL(req.path || PREFIX + '/events', 'http://vapor.local');
    const r = { method: 'GET', path: url.pathname, query: url.searchParams, headers, cookies: parseCookies(headers.cookie) };
    const res = { cookies: [] };
    const denied = this.guard(AUTHED_OR_SETUP, r, res);
    if (denied) return { answer: withCookies(denied, res.cookies) };
    const eng = this;
    const st = {
      world: this.w.id,
      session: r.session ? r.session.token : '',
      setup: r.session ? '' : headers['x-vos-setup'] || r.cookies.vos_setup || '',
      replay: this.replay(),
      onevent: null,
      onend: null,
      closed: false,
      send(topic, data) {
        if (!st.closed && st.onevent) st.onevent({ topic, data });
      },
      end() {
        if (st.closed) return;
        st.closed = true;
        eng.streams.delete(st);
        if (st.onend) st.onend();
      },
      close() {
        st.closed = true;
        eng.streams.delete(st);
      },
    };
    this.streams.add(st);
    return { stream: st };
  }

  // stillAllowed is the heartbeat's check of a stream's credential.
  stillAllowed(st) {
    if (st.session) return has(this.s.sessions, st.session);
    const w = this.w;
    if (w.waived) return true;
    return !!w.setupCode && codesEqual(st.setup, w.setupCode);
  }

  // ---------- documents as the routes answer them ----------

  systemAnswer() {
    const s = { ...this.doc('system') };
    const hn = asStr(s.hostname);
    s.hostname = hn;
    s.mdns = hn.split('.')[0] + '.local';
    s.uptime_s = Math.trunc((this.now() - this.w.booted) / 1000);
    return s;
  }

  // sunshineAnswer is GET /sunshine: the session only while streaming, and
  // nobody waiting while Sunshine is stopped.
  sunshineAnswer() {
    const s = { ...this.doc('sunshine') };
    let ps = Array.isArray(s.pairings) ? s.pairings : [];
    if (!Array.isArray(s.pairings) || s.running === false) ps = [];
    s.pairings = ps;
    s.pending_pairing = ps.length > 0;
    if (s.streaming !== true) s.session = null;
    return s;
  }

  updateAnswer() {
    const u = { ...this.doc('update') };
    u.busy = !!this.w.stage;
    u.progress = this.w.stage ? this.w.stage.progress : null;
    return u;
  }

  // updateState is the update-state part (held and checked only when set).
  updateState() {
    const u = this.doc('update');
    const st = {};
    for (const k of UPDATE_STATE_KEYS) {
      if (!has(u, k)) continue;
      const v = u[k];
      if ((k === 'held' || k === 'checked') && (v === null || v === '')) continue;
      st[k] = clone(v);
    }
    return st;
  }

  // displayDoc is the display document with learned rebuilt from added and
  // devices; a change asks for a restart.
  displayDoc() {
    const d = this.doc('display');
    const learned = learnedModes(d);
    if (!listsEqual(learned, asList(d.learned))) {
      d.learned = learned;
      d.reboot_needed = true;
    }
    return d;
  }

  // ---------- screens (devserver_display_test.go) ----------
  //
  // GET /display screens is the document's list. The fake never infers and
  // never derives an id: a session.begin's screen is taken as it is, as if
  // the scaler had applied it at once, and a screen's kind is the user's
  // pick when its kind_from is "you", else automatic. Nor does it work out
  // a streaming screen's size_min and size_max: they are the preset's
  // sim.size_ranges for that screen, whatever its kind.
  //
  // steam_ui "resumed" comes only from a patch (the fake has no resume): it
  // stays through a PUT of the screen, goes off and comes back with
  // display.ui_scaling, and the next session.begin or session.end ends it.

  // scaling follows display.ui_scaling: steam_ui is off while it is false,
  // and once it is true again Steam is sized (ok, or resumed when it was)
  // while a session runs, else idle.
  scaling(on) {
    const d = this.doc('display');
    d.ui_scaling = on;
    if (!on) {
      if (d.steam_ui === 'resumed') this.w.resumed = true;
      d.steam_ui = 'off';
    } else if (d.steam_ui === 'off') {
      d.steam_ui = this.doc('sunshine').streaming !== true ? 'idle' : this.w.resumed ? 'resumed' : 'ok';
    }
  }

  // screenBegin is the display's side of a session.begin: the screen the
  // payload names comes first, keeping the user's size and steam_auto; one
  // that cannot be told apart (id "") is listed only while it streams. Its
  // guess is its kind unless the user picked that. A begin ends a resume.
  screenBegin(stream) {
    const disp = this.doc('display');
    this.w.resumed = false;
    if (disp.ui_scaling !== false && (disp.steam_ui === 'idle' || disp.steam_ui === 'resumed')) disp.steam_ui = 'ok';
    if (Array.isArray(disp.screens)) disp.screens = screensAtRest(disp.screens);
    const ref = stream.screen;
    if (!isObj(ref)) return;
    const id = asStr(ref.id);
    const kind = asStr(ref.kind);
    const from = asStr(ref.kind_from);
    let prev = null;
    const rest = [];
    for (const v of asList(disp.screens)) {
      if (id !== '' && asStr(asObj(v).id) === id) prev = asObj(v);
      else rest.push(v);
    }
    const sc = {
      id, name: asStr(ref.name), kind, kind_from: from, guess: kind, size: 1, steam_auto: false,
      mode: asStr(stream.mode), last_seen: stream.since, ui_scale: asNum(ref.ui_scale), game_dpi: asNum(ref.game_dpi), savable: id !== '',
    };
    if (prev && typeof prev.size === 'number') {
      sc.size = prev.size;
      sc.steam_auto = prev.steam_auto === true;
    }
    const range = asObj(this.w.sizeRanges)[id];
    if (Array.isArray(range)) {
      sc.size_min = range[0];
      sc.size_max = range[1];
    }
    if (from === 'you') sc.guess = asStr(asObj(prev).guess) || 'unknown';
    else if (id !== '') this.guesses()[id] = from;
    disp.screens = [sc, ...rest];
  }

  guesses() {
    if (!isObj(this.w.guessFrom)) this.w.guessFrom = {};
    return this.w.guessFrom;
  }

  // streamingScreen is the id of the screen streaming now ('' none).
  streamingScreen() {
    if (this.doc('sunshine').streaming !== true) return '';
    return asStr(asObj(asObj(this.w.stream).screen).id);
  }

  // editScreen is display.Screens.Edit on a listed screen: a kind (pick ''
  // is automatic) resets the size to 1.0 when it changes it, a size alone
  // pins the kind in effect as the user's unless it is the session's veto
  // (kind_from stream with a kind other than the guess), and a kind or size
  // without steam_auto turns steam_auto off.
  editScreen(id, sc, kindSet, pick, size, steamAuto) {
    let stored = '';
    if (sc.kind_from === 'you') stored = asStr(sc.kind);
    else this.guesses()[id] = asStr(sc.kind_from);
    if (kindSet) {
      if (pick !== stored) sc.size = 1;
      stored = pick;
    }
    if (size !== undefined) {
      sc.size = size;
      const vetoed = sc.kind_from === 'stream' && asStr(sc.guess) !== '' && sc.kind !== sc.guess;
      if (!kindSet && stored === '' && !vetoed) stored = asStr(sc.kind);
    }
    if (steamAuto !== undefined) sc.steam_auto = steamAuto;
    else if (kindSet || size !== undefined) sc.steam_auto = false;
    if (stored !== '') {
      sc.kind = stored;
      sc.kind_from = 'you';
    } else if (sc.kind_from === 'you') {
      this.autoScreen(id, sc);
    }
  }

  // autoScreen makes a picked screen automatic again: its guess, for the
  // reason the fake last saw for its kind. A screen the fake has only ever
  // seen picked says "resolution" ("default" when the guess is unknown).
  autoScreen(id, sc) {
    const guess = asStr(sc.guess) || 'unknown';
    const g = this.guesses();
    let from = has(g, id) ? asStr(g[id]) : '';
    if (!from) from = guess === 'unknown' ? 'default' : 'resolution';
    sc.kind = guess;
    sc.kind_from = from;
  }

  // ---------- power (devserver_power_test.go) ----------

  busy(now) {
    const p = this.doc('power');
    const until = parseTime(p.keep_awake_until);
    if (now < until) return { reason: 'keep-awake', web: false };
    const s = this.doc('sunshine');
    if (s.streaming === true) return { reason: 'streaming to ' + asStr(asObj(s.session).client), web: false };
    const stage = this.w.stage;
    if (stage) {
      const pr = stage.progress;
      if (pr.phase !== 'check' && asStr(pr.version) !== '') {
        return { reason: `installing update ${asStr(pr.version)} (${Math.trunc(asNum(pr.percent))}%)`, web: false };
      }
      return { reason: 'checking for updates', web: false };
    }
    if (this.webUntil(now) > now) return { reason: WEB_REASON, web: true };
    return { reason: '', web: false };
  }

  webUntil(now) {
    const t = this.w.lastTouch;
    if (!t || now >= t + WEB_WINDOW) return 0;
    return t + WEB_WINDOW;
  }

  powerState(now) {
    const p = { ...this.doc('power') };
    if (!(now < parseTime(p.keep_awake_until))) delete p.keep_awake_until;
    delete p.web_until;
    const until = this.webUntil(now);
    if (until) p.web_until = rfc3339(until);
    p.busy = null;
    p.idle_seconds = 0;
    p.shutdown_in = null;
    const b = this.busy(now);
    if (b.reason) {
      p.busy = fakeBusy(b);
      return p;
    }
    const idle = now - this.w.idleSince;
    p.idle_seconds = Math.trunc(idle / 1000);
    const left = this.shutdownIn(idle);
    if (left !== null) p.shutdown_in = left;
    return p;
  }

  shutdownIn(idle) {
    const p = this.doc('power');
    const limit = asNum(p.idle_minutes) * 60000;
    if (p.idle_shutdown !== true || limit <= 0) return null;
    return Math.max(Math.trunc((limit - idle) / 1000), 0);
  }

  // powerCheck is power.tick: busy publishes power.idle once per reason;
  // idle publishes it on every pass, and powers off once idle for
  // idle_minutes.
  powerCheck(now, tick) {
    const w = this.w;
    if (w.installer) return;
    const b = this.busy(now);
    if (b.reason) {
      w.idleSince = now;
      if (w.powerSent !== b.reason) {
        w.powerSent = b.reason;
        this.hubPublish('power.idle', { idle_seconds: 0, shutdown_in: null, busy: fakeBusy(b) });
      }
      return;
    }
    if (!tick && w.powerSent === 'idle') return;
    w.powerSent = 'idle';
    const idle = now - w.idleSince;
    const ev = { idle_seconds: Math.trunc(idle / 1000), shutdown_in: null, busy: null };
    const left = this.shutdownIn(idle);
    if (left !== null) ev.shutdown_in = left;
    this.hubPublish('power.idle', ev);
    if (left === 0 && tick) {
      const minutes = Math.trunc(asNum(this.doc('power').idle_minutes));
      this.emit('system.message', {
        level: 'info',
        text: `Nothing has happened for ${minutes} minutes, so VaporOS is switching off. Wake it with Wake-on-LAN (Moonlight does this for you).`,
      });
      this.restart(-1);
    }
  }

  // ---------- the update stage (devserver_update_test.go) ----------

  startStage(version, from) {
    const w = this.w;
    w.stage = { progress: { phase: 'check', percent: 0, bytes: 0, total: 0, version: '' }, cancelled: false, version, from: from || null };
    if (!from) this.emit('update.progress', w.stage.progress);
    this.schedule('stage-begin', from ? 0 : 600);
  }

  // stageBegin refuses what vosd refuses, then walks the phases.
  stageBegin() {
    const w = this.w;
    const stage = w.stage;
    if (!stage) return;
    const u = this.doc('update');
    const avail = asObj(u.available);
    let target = stage.version;
    const size = asNum(avail.size) || 1420000000;
    if (!target) target = asStr(avail.version);
    const refuse = (p) => {
      w.stage = null;
      this.emit('update.progress', p);
    };
    const staged = asStr(asObj(u.staged).version);
    if (w.trial) {
      refuse({ phase: 'error', percent: 0, bytes: 0, total: 0, version: '', error: `${ERR_ON_TRIAL} (${asStr(u.booted)}, 2 tries left)` });
      return;
    }
    if (u.next_boot !== undefined && u.next_boot !== null && staged === '') {
      refuse({ phase: 'error', percent: 0, bytes: 0, total: 0, version: '', error: ERR_ROLLBACK_PENDING });
      return;
    }
    if (target === '' || target === staged || target === asStr(u.booted)) {
      refuse({ phase: 'idle', percent: 0, bytes: 0, total: 0, version: '' });
      return;
    }
    const start = stage.from ? STAGE_PHASES.findIndex((p) => p.name === stage.from.phase) : -1;
    stage.walk = { target, size, start, i: Math.max(start, 0), s: 0 };
    this.stageTick();
  }

  // stageTick is one step of a phase: update.progress with the percent of
  // the whole update and the bytes of this phase.
  stageTick() {
    const w = this.w;
    const stage = w.stage;
    if (!stage) return;
    const k = stage.walk;
    if (k.i >= STAGE_PHASES.length) {
      this.stageDone(k.target);
      return;
    }
    const ph = STAGE_PHASES[k.i];
    if (stage.cancelled && ph.name !== 'install') {
      const p = { phase: 'cancelled', percent: stage.progress.percent, bytes: 0, total: 0, version: k.target };
      w.stage = null;
      if (ph.name !== 'download') {
        // Writing began by unhooking the idle slot: no rollback target
        // remains until the next stage.
        const u = this.doc('update');
        u.other_slot = null;
        u.next_boot = null;
      }
      this.emit('update.progress', p);
      return;
    }
    const total = ph.bytes || k.size;
    const first = k.i === k.start ? Math.trunc(((stage.from.percent - ph.from) * 100) / Math.max(ph.to - ph.from, 1)) : 0;
    const steps = Math.trunc(ph.took / STAGE_TICK);
    const own = first + Math.trunc(((100 - first) * k.s) / Math.max(steps, 1));
    stage.progress = {
      phase: ph.name,
      percent: ph.from + Math.trunc(((ph.to - ph.from) * own) / 100),
      bytes: Math.trunc((total * own) / 100),
      total,
      version: k.target,
    };
    this.emit('update.progress', stage.progress);
    if (k.s < steps) k.s++;
    else {
      k.i++;
      k.s = 0;
    }
    this.schedule('stage-tick', STAGE_TICK);
  }

  stageDone(target) {
    const w = this.w;
    const u = this.doc('update');
    const other = u.booted_slot === 'b' ? 'a' : 'b';
    u.staged = { version: target, slot: other, at: rfc3339(this.now()) };
    u.last_error = '';
    u.other_slot = { version: target, running: false, bootable: true, counting: true, tries_left: 3, tries_done: 0, entry: `vos-${target}+3.conf` };
    u.next_boot = { slot: other, version: target };
    const held = asObj(u.held);
    if (Object.keys(held).length && compareVersions(target, asStr(held.version)) >= 0) delete u.held;
    w.stage = null;
    this.emit('update.state', this.updateState());
    this.emit('update.progress', { phase: 'done', percent: 100, bytes: 0, total: 0, version: target });
  }

  rollback() {
    const u = this.doc('update');
    const other = isObj(u.other_slot) ? u.other_slot : {};
    const slot = u.booted_slot === 'b' ? 'a' : 'b';
    const v = asStr(other.version);
    if (v === '') return `slot ${slot} has nothing bootable`;
    if (asList(u.failed).includes(v)) return `${ERR_FAILED_BEFORE}: ${v} in slot ${slot}`;
    if (other.bootable !== true && asNum(other.tries_done) > 1) return `slot ${slot} (${v}) used up its boot attempts without starting`;
    const booted = asStr(u.booted);
    const held = asObj(u.held);
    if (compareVersions(v, booted) < 0) u.held = { version: booted, rollback_index: 1790684100 };
    else if (Object.keys(held).length && compareVersions(v, asStr(held.version)) >= 0) delete u.held;
    other.bootable = true;
    u.next_boot = { slot, version: v };
    this.emit('update.state', this.updateState());
    return '';
  }

  // ---------- the installer (devserver_install_test.go) ----------

  setInstall(state, step, percent, message, error) {
    this.w.docs['install-status'] = { state, step, percent, message, error };
    this.emit('install.progress', { step, percent, message, state });
  }

  checkInstall(req) {
    const disk = goTrim(asStr(req.disk));
    if (!disk) return { error: 'no disk given' };
    let mode = goTrim(asStr(req.mode)).toLowerCase();
    if (mode === '') mode = 'erase';
    else if (mode !== 'erase' && mode !== 'repair') return { error: `mode must be "erase" or "repair", not ${goQuote(mode)}` };
    let hostname = goTrim(asStr(req.hostname)).toLowerCase();
    if (hostname === '' && mode === 'erase') hostname = 'vapor';
    if (hostname !== '' && !/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(hostname)) {
      return { error: `invalid hostname ${goQuote(hostname)}: use 1-63 letters, digits and hyphens` };
    }
    if (hostname === 'localhost') return { error: 'invalid hostname: "localhost" is reserved' };
    const password = asStr(req.password);
    if (password !== '') {
      if (runeLen(password) < 8) return { error: 'the admin password needs at least 8 characters' };
      if (utf8Len(password) > 1024 || password.includes('\0')) return { error: 'the admin password is not valid' };
    }
    const tz = goTrim(asStr(req.timezone));
    if (tz !== '' && !/^[A-Za-z0-9_+-]+(\/[A-Za-z0-9_+-]+){0,3}$/.test(tz)) return { error: `invalid timezone ${goQuote(tz)}` };
    for (let u of req.libraries || []) {
      u = goTrim(u);
      if (u !== '' && !/^[A-Za-z0-9-]{1,64}$/.test(u)) return { error: `invalid filesystem UUID ${goQuote(u)}` };
    }
    const dev = '/dev/' + (disk.startsWith('/dev/') ? disk.slice(5) : disk);
    for (const x of asList(this.doc('install-probe').disks)) {
      const d = asObj(x);
      if (asStr(d.path) !== dev) continue;
      if (d.is_live === true) return { error: `${dev} holds the VaporOS installer itself; choose another disk` };
      if (mode === 'repair' && d.has_vaporos !== true) return { error: `${dev} holds no VaporOS installation to repair` };
      return { disk: d, mode, hostname, password };
    }
    return { error: `${dev} is not a disk VaporOS can be installed on` };
  }

  // installSteps are the real steps and messages (install/install.go).
  installSteps(dev, mode, hostname) {
    const part = dev + (dev.includes('nvme') ? 'p2' : '2');
    const version = asStr(this.doc('install-probe').version);
    const steps = [
      ['probe', 0, 'Checking the system'],
      ['probe', 1, 'Reading the VaporOS image from /run/vos/medium/vos'],
      ['probe', 2, `Ready to install VaporOS ${version} on ${dev}`],
    ];
    if (mode === 'repair') {
      steps.push(['partition', 3, 'Checking the data partition'], ['partition', 6, 'Formatting the boot partition'], ['partition', 10, 'Disk prepared']);
    } else {
      steps.push(['partition', 3, 'Erasing ' + dev], ['partition', 5, 'Creating partitions'], ['partition', 8, 'Creating filesystems'], ['partition', 10, 'Disk prepared']);
    }
    for (let pct = 10; pct < 75; pct += 8) steps.push(['write', pct, `Writing VaporOS ${version} to ${part}`]);
    steps.push(
      ['verify', 75, 'Verifying ' + part],
      ['verify', 90, 'Image verified'],
      ['bootloader', 90, 'Installing the bootloader'],
      ['bootloader', 92, 'Writing the boot entry'],
      ['bootloader', 95, 'Bootloader installed'],
      ['configure', 95, 'Configuring ' + (hostname !== '' ? hostname : 'the system')],
      ['configure', 99, 'Finishing'],
    );
    return steps;
  }

  installStep(data) {
    const w = this.w;
    const steps = this.installSteps(data.dev, data.mode, data.hostname);
    const [step, pct, msg] = steps[data.i];
    // An image the probe could not trust fails the install once it is read
    // (install.Service.runJob).
    const badImage = asStr(this.doc('install-probe').source_error);
    if (badImage && pct === 2) {
      w.installing = false;
      this.setInstall('failed', step, 1, 'Installation failed: ' + badImage, badImage);
      return;
    }
    if (w.installFail && step === 'write') {
      w.installing = false;
      this.setInstall('failed', step, pct, 'Installation failed: ' + w.installFail, w.installFail);
      return;
    }
    this.setInstall('running', step, pct, msg, '');
    if (data.i + 1 < steps.length) {
      this.schedule('install-step', 700, { ...data, i: data.i + 1 });
      return;
    }
    w.installing = false;
    this.setInstall('done', 'done', 100, `VaporOS ${asStr(this.doc('install-probe').version)} is installed on ${data.dev}`, '');
    // What the restart boots: a fresh system (the empty preset) with the
    // name and password from the wizard. A repair keeps the disk's name.
    const docs = this.presetDocs(this.fx.presets.empty, this.now());
    const hostname = data.hostname || data.diskHostname || 'vapor';
    const sys = docs.system || (docs.system = {});
    sys.hostname = hostname;
    sys.mdns = hostname + '.local';
    sys.uptime_s = 0;
    w.installed = { docs, errs: {}, installer: false, preset: 'empty', password: data.password };
  }
}

// ---------- tasks ----------

const TASKS = {
  'first-pairing': (e) => e.firstPairingState(),
  'power-tick': (e) => {
    e.powerCheck(e.now(), true);
    if (!e.s.down) e.schedule('power-tick', POWER_INTERVAL);
  },
  heartbeat: (e) => {
    for (const st of Array.from(e.streams)) if (st.world === e.w.id && !e.stillAllowed(st)) st.end();
    e.schedule('heartbeat', HEARTBEAT);
  },
  'stage-begin': (e) => e.stageBegin(),
  'stage-tick': (e) => e.stageTick(),
  'end-stream': (e) => {
    if (e.doc('sunshine').streaming === true) {
      e.emit('session.end', {});
      e.emit('display.changed', {});
    }
  },
  restart: (e, d) => e.goDown(d.ms, d.boot ? clone(d.boot) : e.bootState(null)),
  wake: (e) => e.wake(),
  'install-step': (e, d) => e.installStep(d),
  'ext-tick': (e, d) => extTick(e, d.id),
  'app-step': (e, d) => appStep(e, d.kind, d.id),
  script: (e, d) => {
    const s = e.fx.scripts[d.name];
    const st = s.steps[d.i];
    if (!e.scriptStep(st, d.preset)) return;
    if (d.i + 1 < s.steps.length) e.schedule('script', s.steps[d.i + 1].after || 0, { ...d, i: d.i + 1 }, 'server');
  },
};

// bootNext is what a restart starts: next_boot when set (a staged update or
// a rollback), which becomes the running version, with the old one in the
// other slot.
function bootNext(docs) {
  const u = docs.update || (docs.update = {});
  const sys = docs.system || (docs.system = {});
  const next = asObj(u.next_boot);
  const version = asStr(next.version);
  const slot = asStr(next.slot);
  if (!version) return;
  const old = asStr(u.booted);
  u.booted = version;
  u.booted_slot = slot;
  sys.version = version;
  sys.booted_slot = slot;
  u.staged = null;
  u.next_boot = null;
  // Going back marks the version it leaves bad (boot.MarkBad): its entry
  // counts, with one try done and none left.
  const other = { version: old, running: false, bootable: true, counting: false, tries_left: 0, tries_done: 0, entry: `vos-${old}.conf` };
  if (asStr(asObj(u.held).version) === old) {
    Object.assign(other, { bootable: false, counting: true, tries_done: 1, entry: `vos-${old}+0-1.conf` });
  }
  u.other_slot = other;
  const a = asObj(u.available);
  if (Object.keys(a).length && compareVersions(asStr(a.version), version) <= 0) u.available = null;
}

const fakeBusy = (b) => (b.web ? { reason: b.reason, web: true } : { reason: b.reason });

// ---------- the core's helpers ----------

function withCookies(ans, cookies) {
  if (!cookies.length) return ans;
  return { ...ans, headers: { ...ans.headers, 'set-cookie': cookies.slice() } };
}

function clearCookie(name) {
  return `${name}=; Path=/; Max-Age=0; HttpOnly; SameSite=Strict`;
}

function parseCookies(h) {
  const out = {};
  for (const part of String(h || '').split(';')) {
    const i = part.indexOf('=');
    if (i > 0) out[part.slice(0, i).trim()] = part.slice(i + 1).trim();
  }
  return out;
}

// normalizeCode reads a setup code as a person types it: case, dashes and
// spaces ignored, O as 0 and I or L as 1 (api.NormalizeCode).
function normalizeCode(code) {
  if (utf8Len(code) > 64) return '';
  let out = '';
  for (let ch of code.toUpperCase()) {
    if (ch === '-' || ch === ' ' || ch === '\t') continue;
    if (ch === 'O') ch = '0';
    else if (ch === 'I' || ch === 'L') ch = '1';
    out += ch;
  }
  return out;
}

function codesEqual(given, want) {
  const g = normalizeCode(given);
  const w = normalizeCode(want);
  return g !== '' && w !== '' && g === w;
}

// The limit of wrong passwords and setup codes (api/ratelimit.go): five
// free failures, then 15 s, 30 s, 1 min … up to 15 min each.
function limitCheck(m, now) {
  const st = m.client;
  if (st && now < st.until) return st.until - now;
  return 0;
}

function limitFail(m, now) {
  let st = m.client;
  if (!st || (now >= st.until && now - st.last > 3600000)) st = m.client = { fails: 0, last: 0, until: 0 };
  st.fails++;
  st.last = now;
  if (st.fails >= 5) {
    const shift = st.fails - 5;
    let d = 15 * 60000;
    if (shift < 30) {
      const b = 15000 * 2 ** shift;
      if (b < d) d = b;
    }
    st.until = now + d;
  }
}

function limitReset(m) {
  delete m.client;
}

function tooMany(retryMs) {
  const secs = Math.max(1, Math.ceil(retryMs / 1000));
  return errorAnswer(429, `too many failed attempts; try again in ${goDuration(secs)}`, { 'retry-after': String(secs) });
}

// matchPath matches a ServeMux pattern with {name} segments: the
// parameters, or null.
function matchPath(pattern, path) {
  const ps = pattern.split('/');
  const xs = path.split('/');
  if (ps.length !== xs.length) return null;
  const params = {};
  for (let i = 0; i < ps.length; i++) {
    const p = ps[i];
    if (p.startsWith('{') && p.endsWith('}')) {
      if (!xs[i]) return null;
      try {
        params[p.slice(1, -1)] = decodeURIComponent(xs[i]);
      } catch {
        return null;
      }
    } else if (p !== xs[i]) {
      return null;
    }
  }
  return params;
}

// matchLoose is the core's matchPattern for 405s (slashes trimmed).
function matchLoose(pattern, path) {
  const trim = (s) => s.replace(/^\/+|\/+$/g, '');
  return matchPath('/' + trim(pattern), '/' + trim(path)) !== null;
}

// ---------- routes ----------

// fail writes an error answer the way api.Error does.
const fail = errorAnswer;

const CORE = [
  [
    'GET', '/ping', PUBLIC, function () {
      return { ok: true, mode: this.w.installer ? 'installer' : 'os', version: this.w.version };
    },
  ],
  [
    'GET', '/auth/me', PUBLIC, function (r, res) {
      const info = this.session(r, res);
      return { authenticated: !!info, csrf: info ? info.csrf : '', needs_setup: !this.s.auth.admin, installer: this.w.installer };
    },
  ],
  [
    'POST', '/auth/login', PUBLIC, function (r, res) {
      const b = readJSON(r.body, { password: 'string' });
      if (b.error) return fail(400, b.error);
      const refused = this.checkPassword(b.v.password ?? '', 401, 'wrong password');
      if (refused) return refused;
      // A session cookie the browser arrived with does not survive a login.
      const old = this.session(r, null);
      if (old) delete this.s.sessions[old.token];
      const { csrf } = this.startSession(res);
      this.touch();
      return { csrf };
    },
  ],
  [
    'POST', '/auth/logout', AUTHED, function (r, res) {
      delete this.s.sessions[r.session.token];
      res.cookies.push(clearCookie('vos_session'));
      return {};
    },
  ],
  [
    'POST', '/auth/setup', SETUP, function (r, res) {
      const b = readJSON(r.body, { password: 'string' });
      if (b.error) return fail(400, b.error);
      if (this.w.installer) return fail(409, 'the installer sets the admin password of the installed system');
      const bad = validatePassword(b.v.password ?? '');
      if (bad) return fail(400, bad);
      if (this.s.auth.admin) return fail(409, 'an admin password is already set');
      this.s.auth = { admin: true, password: b.v.password };
      const { csrf } = this.startSession(res);
      res.cookies.push(clearCookie('vos_setup'));
      this.w.setupCode = '';
      return { csrf };
    },
  ],
  [
    'POST', '/auth/password', AUTHED, function (r) {
      const b = readJSON(r.body, { current: 'string', new: 'string' });
      if (b.error) return fail(400, b.error);
      const refused = this.checkPassword(b.v.current ?? '', 403, 'the current password is wrong');
      if (refused) return refused;
      const bad = validatePassword(b.v.new ?? '');
      if (bad) return fail(400, bad);
      this.s.auth = { admin: true, password: b.v.new };
      for (const t of Object.keys(this.s.sessions)) if (t !== r.session.token) delete this.s.sessions[t];
      return {};
    },
  ],
  [
    'GET', '/events', AUTHED_OR_SETUP, function () {
      // Only the replay: a stream is openStream's.
      let body = 'retry: 3000\n\n';
      for (const ev of this.replay()) body += `event: ${ev.topic}\ndata: ${ev.data}\n\n`;
      return rawAnswer(200, { 'content-type': 'text/event-stream', 'cache-control': 'no-store' }, body);
    },
  ],
];

const SYSTEM = [
  ['GET', '/system', AUTHED, function () {
    return this.systemAnswer();
  }],
  ['PUT', '/system/hostname', AUTHED, function (r) {
    const b = readJSON(r.body, { hostname: 'string' });
    if (b.error) return fail(400, b.error);
    const name = goTrim(b.v.hostname ?? '').toLowerCase();
    const bad = validateHostname(name);
    if (bad) return fail(400, bad);
    const sys = this.doc('system');
    sys.hostname = name;
    sys.mdns = name + '.local';
    return {};
  }],
  ['POST', '/system/reboot', AUTHED, function () {
    this.emit('system.message', { level: 'info', text: 'Restarting…' });
    this.restart(8000);
    return {};
  }],
  ['POST', '/system/poweroff', AUTHED, function () {
    this.emit('system.message', { level: 'info', text: 'Shutting down…' });
    this.restart(-1);
    return {};
  }],
  ['GET', '/ssh', AUTHED, function () {
    return this.doc('ssh');
  }],
  ['PUT', '/ssh', AUTHED, function (r) {
    const b = readJSON(r.body, { enabled: 'bool', keys: 'strings' });
    if (b.error) return fail(400, b.error);
    const n = normalizeKeys(b.v.keys || []);
    if (n.error) return fail(400, n.error);
    if (b.v.enabled && !n.keys.length) return fail(400, 'add at least one public key before enabling SSH: the vapor account has no password');
    this.w.docs.ssh = { enabled: !!b.v.enabled, keys: n.keys };
    return this.w.docs.ssh;
  }],
];

const DISPLAY = [
  ['GET', '/display', AUTHED, function () {
    return this.displayDoc();
  }],
  ['POST', '/display/modes', AUTHED, function (r) {
    const b = readJSON(r.body, { mode: 'string' });
    if (b.error) return fail(400, b.error);
    const p = parseMode(b.v.mode ?? '');
    const bad = p.error || checkMode(p.mode);
    if (bad) return fail(400, bad);
    const d = this.displayDoc();
    if (!inCatalogue(p.mode) && !hasMode(asList(d.added), p.mode)) d.added = sortedModes([...asList(d.added), modeString(p.mode)]);
    this.displayDoc();
    this.emit('display.changed', {});
    return { reboot_needed: d.reboot_needed === true };
  }],
  ['DELETE', '/display/modes/{mode}', AUTHED, function (r) {
    const p = parseMode(r.params.mode);
    if (p.error) return fail(400, p.error);
    const d = this.displayDoc();
    const added = asList(d.added);
    const devs = asList(d.devices).filter((dev) => {
      const q = parseMode(asStr(asObj(dev).mode));
      return !q.mode || !sameMode(q.mode, p.mode);
    });
    if (!hasMode(added, p.mode) && devs.length === asList(d.devices).length) {
      return fail(404, `${modeString(p.mode)} is neither an added nor a learned mode`);
    }
    d.added = added.filter((v) => {
      const q = parseMode(asStr(v));
      return !(q.mode && sameMode(q.mode, p.mode));
    });
    d.devices = devs;
    this.displayDoc();
    this.emit('display.changed', {});
    return { reboot_needed: d.reboot_needed === true };
  }],
  ['PUT', '/display/settings', AUTHED, function (r) {
    const b = readJSON(r.body, { hdr: 'bool', virtual_connector: 'string', ui_scaling: 'bool' });
    if (b.error) return fail(400, b.error);
    const d = this.doc('display');
    const c = b.v.virtual_connector;
    if (c !== undefined && c !== asStr(d.virtual_connector)) {
      if (d.profile === 'none') return fail(409, 'no supported GPU for a virtual display');
      const conn = asList(d.connectors).find((x) => asStr(asObj(x).name) === c);
      if (!conn || !(c.startsWith('DP-') || c.startsWith('HDMI-'))) {
        return fail(400, `${goQuote(c)} is not a DP or HDMI connector of ${asStr(asObj(this.doc('system').gpu).name)}`);
      }
      // c becomes the virtual connector from the next boot; the old one is free.
      const old = asStr(d.virtual_connector);
      const free = [...asList(d.available_connectors), old].filter((n) => n !== c && n !== '');
      free.sort((x, y) => (asStr(x) < asStr(y) ? -1 : asStr(x) > asStr(y) ? 1 : 0));
      d.virtual_connector = c;
      d.available_connectors = free;
      d.reboot_needed = true;
    }
    if (b.v.hdr !== undefined) d.hdr = b.v.hdr;
    if (b.v.ui_scaling !== undefined) this.scaling(b.v.ui_scaling);
    this.emit('display.changed', {});
    return {};
  }],
  ['PUT', '/display/screens/{id}', AUTHED, function (r) {
    const b = readJSON(r.body, { kind: 'string', size: 'float', steam_auto: 'bool' });
    if (b.error) return fail(400, b.error);
    const { kind, size, steam_auto: steamAuto } = b.v;
    let pick = '';
    if (kind !== undefined && kind !== 'auto') {
      if (!USER_KINDS.includes(kind)) return fail(400, ERR_BAD_KIND);
      pick = kind;
    }
    if (size !== undefined && !(size >= 0.4 && size <= 2.5)) return fail(400, ERR_BAD_SIZE);
    const id = r.params.id;
    const sc = screenByID(this.doc('display'), id);
    if (!sc) return fail(404, ERR_NO_SCREEN);
    this.editScreen(id, sc, kind !== undefined, pick, size, steamAuto);
    this.emit('display.changed', {});
    return sc;
  }],
  ['DELETE', '/display/screens/{id}', AUTHED, function (r) {
    const id = r.params.id;
    const d = this.doc('display');
    const sc = screenByID(d, id);
    if (!sc) return fail(404, ERR_NO_SCREEN);
    if (this.streamingScreen() === id) {
      // The device streaming now starts afresh at once, as its next
      // session would, and stays listed.
      if (sc.kind_from === 'you') this.autoScreen(id, sc);
      sc.size = 1;
      sc.steam_auto = false;
    } else {
      d.screens = asList(d.screens).filter((v) => asStr(asObj(v).id) !== id);
      delete this.guesses()[id];
    }
    this.emit('display.changed', {});
    return {};
  }],
  // The fake keeps no hint: it checks the body as the real route does.
  ['POST', '/display/hint', AUTHED, function (r) {
    const b = readJSON(r.body, { w: 'int', h: 'int', dpr: 'float', touch: 'int' });
    if (b.error) return fail(400, b.error);
    const { w = 0, h = 0, dpr = 0, touch = 0 } = b.v;
    if (w < 1 || w > 20000 || h < 1 || h > 20000) return fail(400, 'w and h must be between 1 and 20000');
    if (!(dpr >= 0.5 && dpr <= 8)) return fail(400, 'dpr must be between 0.5 and 8');
    if (touch < 0 || touch > 20) return fail(400, 'touch must be between 0 and 20');
    return {};
  }],
];

const UPDATE = [
  ['GET', '/update', AUTHED, function () {
    return this.updateAnswer();
  }],
  ['POST', '/update/check', AUTHED, function () {
    const u = this.doc('update');
    const now = rfc3339(this.now());
    u.checked = now;
    if (isObj(u.available) && Object.keys(u.available).length) u.available.checked = now;
    if (asStr(u.last_error).startsWith('check: ')) u.last_error = '';
    this.emit('update.state', this.updateState());
    return { available: u.available ?? null };
  }],
  ['POST', '/update/stage', AUTHED, function (r) {
    const b = readJSON(r.body, { version: 'string' });
    if (b.error && !b.eof) return fail(400, b.error);
    const version = (b.v && b.v.version) || '';
    if (version !== '' && !validVersion(version)) return fail(400, `invalid version ${goQuote(version)}`);
    if (this.w.stage) return fail(409, ERR_BUSY);
    this.startStage(version, null);
    return {};
  }],
  ['POST', '/update/cancel', AUTHED, function () {
    const st = this.w.stage;
    if (!st) return fail(409, 'no update is running');
    if (st.progress.phase === 'install' || st.progress.phase === 'done') {
      return fail(409, 'VaporOS is already installing the update; it takes a few seconds');
    }
    st.cancelled = true;
    return {};
  }],
  ['POST', '/update/activate', AUTHED, function () {
    const u = this.doc('update');
    if (this.w.stage) return fail(409, 'an update is still being installed');
    if (asStr(asObj(u.staged).version) === '') return fail(409, 'no update is staged');
    this.restart(8000);
    return {};
  }],
  ['POST', '/update/rollback', AUTHED, function () {
    const bad = this.rollback();
    return bad ? fail(409, bad) : {};
  }],
  ['PUT', '/update/settings', AUTHED, function (r) {
    const b = readJSON(r.body, { channel: 'string', auto: 'string' });
    if (b.error) return fail(400, b.error);
    const { channel, auto } = b.v;
    if (channel !== undefined && channel !== '' && !validChannel(channel)) return fail(400, `invalid channel ${goQuote(channel)}`);
    if (auto !== undefined && auto !== 'stage' && auto !== 'off') return fail(400, 'auto must be "stage" or "off"');
    const u = this.doc('update');
    const cfg = isObj(u.config) ? u.config : {};
    if (channel !== undefined) {
      const ch = channel || 'main';
      if (cfg.channel !== ch) {
        // What the old channel offered says nothing about the new one.
        u.available = null;
        this.emit('update.state', this.updateState());
      }
      cfg.channel = ch;
    }
    if (auto !== undefined) cfg.auto = auto;
    u.config = cfg;
    return {};
  }],
];

const SUNSHINE = [
  ['GET', '/sunshine', AUTHED, function () {
    return this.sunshineAnswer();
  }],
  ['POST', '/sunshine/pair', AUTHED, function (r) {
    const b = readJSON(r.body, { pin: 'string', name: 'string', pairing_id: 'string', kind: 'string' });
    if (b.error) return fail(400, b.error);
    const pin = goTrim(b.v.pin ?? '');
    let name = goTrim(b.v.name ?? '');
    const pid = b.v.pairing_id ?? '';
    const kind = b.v.kind ?? '';
    if (!/^[0-9]{4}$/.test(pin)) return fail(400, 'the PIN is the 4 digits Moonlight shows');
    if (utf8Len(name) > 128 || /[\0\r\n]/.test(name)) return fail(400, 'the device name must be at most 128 characters on one line');
    if (pid !== '' && !/^[0-9A-Fa-f]{32}$/.test(pid)) return fail(400, 'invalid pairing_id');
    if (kind !== '' && !USER_KINDS.includes(kind)) return fail(400, ERR_PAIR_KIND);
    const s = this.doc('sunshine');
    const ps = asList(s.pairings);
    let id = pid;
    if (id === '') {
      if (ps.length === 0) return fail(409, 'no device is waiting to pair: start pairing in Moonlight, then enter the PIN it shows');
      if (ps.length > 1) return fail(409, `${ps.length} devices are waiting to pair; choose which one this PIN is for`);
      id = asStr(asObj(ps[0]).id);
    }
    let waiting = null;
    const rest = [];
    for (const p of ps) {
      if (asStr(asObj(p).id) === id) waiting = asObj(p);
      else rest.push(p);
    }
    // Sunshine answers false for a wrong PIN and for a device that stopped
    // waiting alike.
    if (!waiting || pin !== DEV_PIN) return fail(400, 'pairing failed: check the PIN and try again');
    // The browser is never the waiting device here, so no name comes from
    // its User-Agent; a picked kind is a hint nothing the fake answers shows.
    if (name === '') name = goTrim(asStr(waiting.name));
    if (name === '') name = 'Moonlight';
    const c = this.doc('sunshine-clients');
    c.clients = [...asList(c.clients), { uuid: this.uuid(), name, enabled: true }];
    this.emit('pairing.state', { pairings: rest });
    return {};
  }],
  ['GET', '/sunshine/clients', AUTHED, function () {
    return this.doc('sunshine-clients');
  }],
  ['DELETE', '/sunshine/clients/{uuid}', AUTHED, function (r) {
    const uuid = r.params.uuid;
    if (!/^[0-9A-Za-z-]{1,64}$/.test(uuid)) return fail(400, 'invalid client uuid');
    const c = this.doc('sunshine-clients');
    const all = asList(c.clients);
    const keep = all.filter((cl) => asStr(asObj(cl).uuid) !== uuid);
    if (keep.length === all.length) return fail(404, `no paired client ${uuid}`);
    c.clients = keep;
    return {};
  }],
  ['GET', '/sunshine/settings', AUTHED, function () {
    return this.doc('sunshine-settings');
  }],
  ['PUT', '/sunshine/settings', AUTHED, function (r) {
    const b = readJSON(r.body, { encoder: 'string', bitrate_kbps_max: 'int', audio_sink: 'string', gamepad: 'string' });
    if (b.error) return fail(400, b.error);
    const doc = this.doc('sunshine-settings');
    const set = {
      encoder: asStr(doc.encoder),
      bitrate_kbps_max: Math.trunc(asNum(doc.bitrate_kbps_max)),
      audio_sink: asStr(doc.audio_sink),
      gamepad: asStr(doc.gamepad),
    };
    if (b.v.encoder !== undefined) set.encoder = b.v.encoder;
    if (b.v.bitrate_kbps_max !== undefined) set.bitrate_kbps_max = b.v.bitrate_kbps_max;
    if (b.v.audio_sink !== undefined) set.audio_sink = goTrim(b.v.audio_sink);
    if (b.v.gamepad !== undefined) set.gamepad = b.v.gamepad;
    const bad = validateSettings(set);
    if (bad) return fail(400, bad);
    Object.assign(doc, set);
    return doc;
  }],
  ['GET', '/sunshine/logs', AUTHED, function () {
    let lines = asList(this.w.docs['sunshine-logs']);
    if (lines.length > 2000) lines = lines.slice(lines.length - 2000);
    return rawAnswer(200, { 'content-type': 'text/plain; charset=utf-8', 'cache-control': 'no-store' }, lines.map((l) => asStr(l) + '\n').join(''));
  }],
  ['POST', '/sunshine/restart', AUTHED, function () {
    // Sunshine comes back: its API answers again.
    for (const k of Object.keys(this.w.errs)) if (k.includes(' /sunshine')) delete this.w.errs[k];
    this.emit('sunshine.state', { running: true });
    return {};
  }],
  ['POST', '/sunshine/end-stream', AUTHED, function () {
    if (this.doc('sunshine').streaming !== true) return fail(409, 'nothing is streaming');
    // Closing the app ends the stream; the prep-cmd undo ends the session.
    this.schedule('end-stream', 500);
    return {};
  }],
];

const STORAGE = [
  ['GET', '/storage', AUTHED, function () {
    return this.doc('storage');
  }],
  ['POST', '/storage/libraries', AUTHED, function (r) {
    const b = readJSON(r.body, { uuid: 'string' });
    if (b.error) return fail(400, b.error);
    const uuid = b.v.uuid ?? '';
    if (!/^[0-9A-Za-z][0-9A-Za-z-]{0,63}$/.test(uuid)) return fail(400, 'invalid filesystem uuid');
    let d = null;
    for (const x of asList(this.doc('storage').disks)) {
      const y = asObj(x);
      if (asStr(y.uuid) === uuid && asStr(y.fstype) !== '' && y.missing !== true) d = y;
    }
    if (!d) return fail(404, `no filesystem with uuid ${uuid} is attached`);
    if (d.is_system === true) return fail(400, `${asStr(d.path)} is part of the VaporOS system disk`);
    if (!libraryFS(asStr(d.fstype))) {
      return fail(400, `${asStr(d.fstype)} filesystems cannot hold a Steam library (use ext4, btrfs, xfs, f2fs or NTFS)`);
    }
    const mp = '/var/mnt/' + asStr(d.label);
    let library = mp;
    const hadGames = d.steam_library === true;
    const dir = asStr(d.library_dir);
    if (hadGames && dir !== '' && dir !== '.') library = joinPath(mp, dir);
    else if (!hadGames) {
      library = joinPath(mp, 'SteamLibrary'); // made on adoption, owned by vapor
      d.steam_library = true;
      d.library_dir = 'SteamLibrary';
    }
    const pending = this.doc('sunshine').streaming === true;
    d.adopted = true;
    d.mounted_at = mp;
    d.registered = !pending;
    if (d.free === undefined || d.free === null) d.free = asNum(d.size) * 0.6;
    delete d.registration_pending;
    if (pending) d.registration_pending = true;
    return { mountpoint: mp, library, registered: !pending, registration_pending: pending, hint: adoptHint(library, hadGames, !pending, pending) };
  }],
  ['DELETE', '/storage/libraries/{uuid}', AUTHED, function (r) {
    const uuid = r.params.uuid;
    if (!/^[0-9A-Za-z][0-9A-Za-z-]{0,63}$/.test(uuid)) return fail(400, 'invalid filesystem uuid');
    const st = this.doc('storage');
    const keep = [];
    let found = false;
    for (const x of asList(st.disks)) {
      const d = asObj(x);
      if (asStr(d.uuid) !== uuid || d.adopted !== true) {
        keep.push(x);
        continue;
      }
      found = true;
      if (d.missing === true) continue; // an adopted drive that is not attached is simply forgotten
      d.adopted = false;
      d.registered = false;
      delete d.mounted_at;
      delete d.free;
      delete d.registration_pending;
      keep.push(d);
    }
    if (!found) return fail(404, `no adopted library with uuid ${uuid}`);
    st.disks = keep;
    return {};
  }],
];

const POWER = [
  ['GET', '/power', AUTHED, function () {
    return this.powerState(this.now());
  }],
  ['PUT', '/power', AUTHED, function (r) {
    const b = readJSON(r.body, { idle_shutdown: 'bool', idle_minutes: 'int', profile: 'string' });
    if (b.error) return fail(400, b.error);
    const m = b.v.idle_minutes;
    if (m !== undefined && (m < 1 || m > 1440)) return fail(400, 'idle_minutes must be between 1 and 1440');
    const p = this.doc('power');
    const plan = b.v.profile;
    if (plan !== undefined) {
      if (!PROFILES.includes(plan)) return fail(400, 'profile must be power-saver, balanced or performance');
      if (!asList(p.profiles).includes(plan)) return fail(409, `this PC does not offer the ${plan} power plan`);
      p.profile = plan;
    }
    if (b.v.idle_shutdown !== undefined) p.idle_shutdown = b.v.idle_shutdown;
    if (m !== undefined) p.idle_minutes = m;
    return this.powerState(this.now());
  }],
  ['POST', '/power/keep-awake', AUTHED, function (r) {
    const b = readJSON(r.body, { minutes: 'int' });
    if (b.error) return fail(400, b.error);
    const m = b.v.minutes;
    if (m === undefined || m < 0 || m > MAX_KEEP_AWAKE) return fail(400, `minutes must be between 0 and ${MAX_KEEP_AWAKE}`);
    const p = this.doc('power');
    const now = this.now();
    delete p.keep_awake_until;
    if (m > 0) {
      p.keep_awake_until = rfc3339(now + m * 60000);
      this.w.idleSince = now;
    }
    this.powerCheck(now, false);
    return {};
  }],
];

const STATUS = [
  ['GET', '/status', AUTHED, function () {
    const sun = this.sunshineAnswer();
    const stream = sun.streaming === true ? streamAnswer(this.w.stream, sun.session, this.doc('display')) : null;
    delete sun.session;
    const pw = this.powerState(this.now());
    delete pw.wol;
    const up = this.updateAnswer();
    const disp = this.doc('display');
    return { system: this.systemAnswer(), sunshine: sun, stream, display: disp, update: up, power: pw, restart: extensionsRestart(restartReasons(up, disp), this.doc('extensions')) };
  }],
];

const INSTALL = [
  ['GET', '/install/probe', SETUP, function (r) {
    const p = { ...this.doc('install-probe') };
    p.source = r.query.get('source') || '';
    delete p.channel;
    const ch = r.query.get('channel') || '';
    if (ch) p.channel = ch;
    return p;
  }],
  ['POST', '/install', SETUP, function (r) {
    const b = readJSON(r.body, {
      disk: 'string', mode: 'string', hostname: 'string', password: 'string',
      timezone: 'string', libraries: 'strings', source: 'string', channel: 'string',
    });
    if (b.error) return fail(400, b.error);
    if (this.w.installing) return fail(409, 'an installation is already running');
    const c = this.checkInstall(b.v);
    if (c.error) return fail(400, c.error);
    this.w.installing = true;
    this.setInstall('running', 'probe', 0, 'Starting the installation', '');
    this.schedule('install-step', 700, {
      i: 0, dev: asStr(c.disk.path), mode: c.mode, hostname: c.hostname, password: c.password, diskHostname: asStr(c.disk.hostname),
    });
    return jsonAnswer(202, { job: hex(this.random(8)) });
  }],
  ['GET', '/install/status', SETUP, function () {
    return this.doc('install-status');
  }],
  ['POST', '/install/reboot', SETUP, function () {
    if (this.w.installing) return fail(409, 'an installation is running');
    // The ISO restarts into the installed system, or into itself.
    this.restart(20000, this.w.installed);
    return {};
  }],
];

// ---------- the extensions (devserver_extensions_test.go) ----------

// EXT_TICK is how often a download moves on; it takes eight steps.
const EXT_TICK = 400;

const extList = (doc) => asList(asObj(doc).extensions).map(asObj);
const findExt = (doc, id) => extList(doc).find((x) => asStr(x.id) === id) || null;
const extSetting = (x, key) => asList(x.settings).map(asObj).find((s) => asStr(s.key) === key) || null;
const extTotal = (x) => Math.max(asNum(x.size), 1);

// extLookup is extension id, or the 404.
function extLookup(e, id) {
  return findExt(e.doc('extensions'), id) || fail(404, `no extension ${JSON.stringify(id)}`);
}

// drivePath is extensions.drivePath: the system drive (/var), or a game
// drive's folder (/var/mnt/<name>).
function drivePath(p) {
  if (p === '/var') return true;
  const name = p.startsWith('/var/mnt/') ? p.slice('/var/mnt/'.length) : '';
  return /^[A-Za-z0-9._-]{1,255}$/.test(name) && name !== '.' && name !== '..';
}

// checkSetting is extensions.CheckSetting: the value as stored, or the 400.
// A required disk setting does not take "" (no drive).
function checkSetting(s, key, v) {
  switch (s.type) {
    case 'bool':
      return typeof v === 'boolean' ? v : fail(400, `${key} must be true or false`);
    case 'choice': {
      const choices = asList(s.choices).map(asStr);
      return typeof v === 'string' && choices.includes(v) ? v : fail(400, `${key} must be one of ${choices.join(', ')}`);
    }
    case 'disk':
      if (typeof v === 'string' && (drivePath(v) || (v === '' && s.required !== true))) return v;
      return s.required === true
        ? fail(400, `${key} must be the system drive (/var) or a game drive (a folder in /var/mnt)`)
        : fail(400, `${key} must be the system drive (/var), a game drive (a folder in /var/mnt) or empty`);
  }
  return fail(400, `${key} is a kind of setting this VaporOS does not know`);
}

// missingDrive is why adding x is refused for a drive (extensions'
// checkDrives): x, or a requirement it adds, has a required disk setting
// without one (in values for x, else the card's value); '' when none is.
function missingDrive(x, values, adding) {
  const name = asStr(x.name);
  for (const a of [...adding, x]) {
    for (const s of asList(a.settings).map(asObj)) {
      if (s.type !== 'disk' || s.required !== true) continue;
      const own = asStr(a.id) === asStr(x.id) && Object.hasOwn(values, asStr(s.key));
      if (asStr(own ? values[asStr(s.key)] : s.value) !== '') continue;
      if (asStr(a.id) === asStr(x.id)) return `${name} needs a game drive. Pick one to add it.`;
      const n = asStr(a.name);
      return `${name} needs ${n}, which needs a game drive. Add ${n} first.`;
    }
  }
  return '';
}

// checkExtSettings checks every key of set, in order, against x's
// settings: the values as stored, or the 400.
function checkExtSettings(x, set) {
  const out = {};
  for (const k of Object.keys(asObj(set)).sort()) {
    const s = extSetting(x, k);
    if (!s) return fail(400, `unknown setting ${JSON.stringify(k)}`);
    const v = checkSetting(s, k, set[k]);
    if (isAnswer(v)) return v;
    out[k] = v;
  }
  return out;
}

// moduleSetting is "key feeds x's kernel module options": changing it
// takes the password.
function moduleSetting(x, key) {
  const s = extSetting(x, key);
  return !!s && s.needs_password === true;
}

// ownPassword is whether adding x itself takes the password: it runs as
// root or sets kernel module options.
const ownPassword = (x) => x.runs_as_root === true || x.module_options === true;

// needsPassword is whether adding x takes the password: it, or a
// requirement not added yet (directly or not), does.
function needsPassword(doc, x) {
  const seen = new Set();
  const walk = (m, own) => {
    const id = asStr(m.id);
    if (seen.has(id)) return false;
    seen.add(id);
    if (ownPassword(m) && (own || (m.wanted !== true && m.core !== true))) return true;
    return asList(m.requires).some((r) => {
      const dep = findExt(doc, asStr(r));
      return !!dep && walk(dep, false);
    });
  };
  return walk(x, true);
}

// MAX_ACTION_ARGS is extensions.maxActionArgs, in bytes.
const MAX_ACTION_ARGS = 64 << 10;

// STARTED_OFF is a card's reason after a start without extensions.
const STARTED_OFF = 'VaporOS started without extensions this time. Restart to start them again.';

// settingDefault is a setting's value without a settings file.
function settingDefault(s) {
  if (s.type === 'bool') return false;
  if (s.type === 'choice' && asList(s.choices).length) return asList(s.choices)[0];
  return '';
}

// checkExtPassword is the admin password check (api.Server.Reauth), less
// the login limit.
function checkExtPassword(e, pw, what) {
  if (!pw) return fail(403, `${what} needs the admin password`);
  if (!e.s.auth.admin) return fail(409, 'no admin password is set yet; finish setup first');
  if (pw !== e.s.auth.password) return fail(403, 'the password is wrong');
  return null;
}

// addingExt is what adding x adds: x and what it requires, directly or
// not, less what is wanted or core.
function addingExt(e, x) {
  const out = [];
  const seen = new Set();
  const walk = (m) => {
    const id = asStr(m.id);
    if (seen.has(id)) return;
    seen.add(id);
    for (const r of asList(m.requires)) {
      const dep = findExt(e.doc('extensions'), asStr(r));
      if (dep) walk(dep);
    }
    if (m.wanted !== true && m.core !== true) out.push(m);
  };
  walk(x);
  return out;
}

// addExt marks x wanted: one this boot mounted is back at once, any other
// downloads, then waits for a restart.
function addExt(e, x) {
  x.wanted = true;
  x.reason = '';
  x.progress = null;
  if (x.mounted === true) {
    x.state = 'installed';
    x.web_running = isObj(x.web);
    return;
  }
  x.state = 'installing';
  x.progress = { bytes: 0, total: extTotal(x) };
  e.schedule('ext-tick', EXT_TICK, { id: asStr(x.id) });
}

function extTick(e, id) {
  const x = findExt(e.doc('extensions'), id);
  if (!x || x.state !== 'installing') return;
  const p = asObj(x.progress);
  let total = asNum(p.total);
  if (total <= 0) total = extTotal(x);
  const done = Math.min(total, asNum(p.bytes) + Math.ceil(total / 8));
  x.progress = { bytes: done, total };
  if (done >= total) {
    x.state = 'restart-needed';
    x.progress = null;
  }
  extChanged(e);
  if (done < total) e.schedule('ext-tick', EXT_TICK, { id });
}

function resumeExtInstalls(e) {
  for (const x of extList(e.doc('extensions'))) if (x.state === 'installing') e.schedule('ext-tick', EXT_TICK, { id: asStr(x.id) });
}

// extRequiredBy is the wanted or core cards that require id.
function extRequiredBy(doc, id) {
  return extList(doc).filter((m) => (m.wanted === true || m.core === true) && asList(m.requires).includes(id)).map((m) => asStr(m.id));
}

// joinNames is "A", "A and B" or "A, B and C".
function joinNames(names) {
  if (names.length < 2) return names.join('');
  return `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`;
}

// refreshExtensions recomputes who requires whom, whether adding one takes
// the password, and the restart a restart-needed card waits for, which may
// happen by itself; not while the next start leaves the extensions out,
// which takes the restart after it, as the reason says.
function refreshExtensions(doc) {
  const cards = extList(doc);
  const adding = [];
  const removing = [];
  const changing = [];
  for (const m of cards) {
    m.required_by = cards.filter((o) => (o.wanted === true || o.core === true) && asList(o.requires).includes(asStr(m.id))).map((o) => o.id);
    m.needs_password = needsPassword(doc, m);
    if (m.state !== 'restart-needed') continue;
    const name = asStr(m.name);
    if (m.mounted !== true) adding.push(name);
    else if (m.wanted !== true) removing.push(name);
    else changing.push(name);
  }
  if (adding.length + removing.length + changing.length === 0) {
    doc.restart = { needed: false, auto: false, reason: '' };
    return;
  }
  const parts = [];
  if (adding.length) parts.push(`adding ${joinNames(adding)}`);
  if (removing.length) parts.push(`removing ${joinNames(removing)}`);
  if (changing.length) parts.push(`changing the settings of ${joinNames(changing)}`);
  // With skip_once the next start mounts nothing: the restart after it does.
  if (doc.skip_once === true) {
    doc.restart = { needed: true, auto: false, reason: `The next start is without extensions. Restart again after it to finish ${joinNames(parts)}.` };
    return;
  }
  doc.restart = { needed: true, auto: true, reason: `Restart to finish ${joinNames(parts)}.` };
}

// extChanged brings required_by and restart up to date, publishes the
// document and returns it.
function extChanged(e) {
  const doc = e.doc('extensions');
  refreshExtensions(doc);
  e.emit('extensions.state', doc);
  return doc;
}

// extensionsRestart adds the extensions to GET /status's restart reasons:
// none while the next start leaves them out.
function extensionsRestart(restart, ext) {
  if (asObj(asObj(ext).restart).needed !== true || asObj(ext).skip_once === true) return restart;
  restart.reasons.push({ kind: 'extensions' });
  restart.needed = true;
  return restart;
}

// bootExtensions is what a restart starts: what is wanted and was waiting
// (or was left out by the restart before) is mounted, what is not wanted
// any more is gone, a download starts over. With skip_once nothing is
// mounted, and what is wanted needs attention until the next restart.
function bootExtensions(docs) {
  if (!isObj(docs.extensions)) return;
  const doc = docs.extensions;
  const skip = doc.skip_once === true;
  for (const x of extList(doc)) {
    const wanted = x.wanted === true || x.core === true;
    if (x.state === 'installing') {
      x.progress = { bytes: 0, total: extTotal(x) };
    } else if (x.state === 'restart-needed' || (x.state === 'needs-attention' && x.reason === STARTED_OFF)) {
      x.mounted = wanted;
      x.progress = null;
      x.reason = '';
      x.state = wanted ? 'installed' : 'not-installed';
    }
    if (skip && x.mounted === true) {
      x.mounted = false;
      x.state = 'not-installed';
      if (wanted) {
        x.state = 'needs-attention';
        x.reason = STARTED_OFF;
      }
    }
    x.web_running = x.mounted === true && wanted && isObj(x.web);
  }
  doc.skip_once = false;
  refreshExtensions(doc);
}

const EXTENSIONS = [
  ['GET', '/extensions', AUTHED, function () {
    return this.doc('extensions');
  }],
  ['POST', '/extensions/skip-once', AUTHED, function () {
    this.doc('extensions').skip_once = true;
    extChanged(this);
    return {};
  }],
  ['DELETE', '/extensions/skip-once', AUTHED, function () {
    this.doc('extensions').skip_once = false;
    extChanged(this);
    return {};
  }],
  ['POST', '/extensions/{id}', AUTHED, function (r) {
    const b = readJSON(r.body, { options: 'object', password: 'string' });
    if (b.error && !b.eof) return fail(400, b.error);
    const v = b.v || {};
    const x = extLookup(this, r.params.id);
    if (isAnswer(x)) return x;
    const name = asStr(x.name);
    if (x.state === 'not-in-this-version') return fail(409, `This version of VaporOS does not have ${name}.`);
    if (x.core === true) return fail(409, `${name} is part of VaporOS and always on.`);
    const values = checkExtSettings(x, v.options);
    if (isAnswer(values)) return values;
    const adding = addingExt(this, x);
    const drive = missingDrive(x, values, adding);
    if (drive) return fail(400, drive);
    if (Object.keys(values).some((k) => moduleSetting(x, k)) || adding.some(ownPassword)) {
      const no = checkExtPassword(this, v.password, `Adding ${name}`);
      if (no) return no;
    }
    for (const [k, val] of Object.entries(values)) extSetting(x, k).value = val;
    for (const a of adding) addExt(this, a);
    return extChanged(this);
  }],
  ['DELETE', '/extensions/{id}', AUTHED, function (r) {
    const purge = r.query.get('purge') ?? '';
    if (!['', '0', '1'].includes(purge)) return fail(400, 'purge must be 0 or 1');
    const x = extLookup(this, r.params.id);
    if (isAnswer(x)) return x;
    const name = asStr(x.name);
    if (x.core === true) return fail(409, `${name} is part of VaporOS and cannot be removed.`);
    const by = extRequiredBy(this.doc('extensions'), asStr(x.id)).map((id) => asStr(findExt(this.doc('extensions'), id).name));
    if (by.length) return fail(409, `${joinNames(by)} needs ${name}. Remove ${joinNames(by)} first.`);
    x.wanted = false;
    x.reason = '';
    x.progress = null;
    x.web_running = false;
    x.state = x.mounted === true ? 'restart-needed' : 'not-installed';
    // Purging deletes settings/<id>.json: the settings read as defaults.
    if (purge === '1') for (const s of asList(x.settings).map(asObj)) s.value = settingDefault(s);
    return extChanged(this);
  }],
  ['PUT', '/extensions/{id}/settings', AUTHED, function (r) {
    const b = readJSON(r.body, { settings: 'object', password: 'string' });
    if (b.error && !b.eof) return fail(400, b.error);
    const v = b.v || {};
    const x = extLookup(this, r.params.id);
    if (isAnswer(x)) return x;
    const values = checkExtSettings(x, v.settings);
    if (isAnswer(values)) return values;
    const modules = Object.entries(values).some(([k, val]) => moduleSetting(x, k) && extSetting(x, k).value !== val);
    if (modules) {
      const no = checkExtPassword(this, v.password, 'Changing this setting');
      if (no) return no;
    }
    for (const [k, val] of Object.entries(values)) extSetting(x, k).value = val;
    // New module options are a new set, which the next restart tries.
    if (modules && x.mounted === true && x.wanted === true) x.state = 'restart-needed';
    return extChanged(this);
  }],
  ['POST', '/extensions/{id}/actions/{name}', AUTHED, function (r) {
    const text = r.body == null ? '' : String(r.body);
    if (goTrim(text)) {
      const b = readJSON(text, {});
      if (b.error) return fail(400, b.error);
      // json.RawMessage keeps whatever args is, null too.
      const data = JSON.parse(text);
      const key = isObj(data) ? Object.keys(data).filter((k) => k.toLowerCase() === 'args').pop() : undefined;
      if (key !== undefined && !isObj(data[key])) return fail(400, 'args must be an object');
      if (key !== undefined && utf8Len(JSON.stringify(data[key])) > MAX_ACTION_ARGS) return fail(400, 'args is too large');
    }
    const x = extLookup(this, r.params.id);
    if (isAnswer(x)) return x;
    const name = asStr(x.name);
    if (!asList(x.actions).some((a) => asStr(asObj(a).name) === r.params.name)) return fail(404, `${name} has no action ${JSON.stringify(r.params.name)}`);
    if (x.mounted !== true) return fail(409, `${name} is not running yet. Restart VaporOS first.`);
    return this.doc('extensions');
  }],
  ['POST', '/extensions/{id}/retry', AUTHED, function (r) {
    const x = extLookup(this, r.params.id);
    if (isAnswer(x)) return x;
    if (x.state === 'needs-attention' && (x.wanted === true || x.core === true)) addExt(this, x);
    return extChanged(this);
  }],
];

// ---------- Apps (devserver_apps_test.go) ----------

// A finished archive unpacks in APP_UNPACK_STEPS steps of APP_TICK, then
// is scanned (an installer's archive is then ready to install from
// APP_SETUP_INSTALLER, its files unchecked: it holds no MD5 list); a
// finished installer with an .md5 file among its files is checked in
// APP_VERIFY_STEPS steps of at most APP_VERIFY_STEP bytes (and checks out);
// a tile started in the stream runs for APP_INSTALL_RUN (an
// installer, then the scan of what it installed) or APP_PLAY_RUN; Restart
// Steam adds the pending tiles after APP_RESTART.
const APP_TICK = 400;
const APP_INSTALL_RUN = 2000;
const APP_PLAY_RUN = 4000;
const APP_RESTART = 1200;
const APP_UNPACK_STEPS = 5;
const APP_VERIFY_STEPS = 3;
const APP_FETCH_STEPS = 3;
const APP_VERIFY_STEP = 2 * 2 ** 30; // a preset's large check can be read before it ends
const APP_MAX_CHUNK = 16 << 20;
const APP_TOTAL = 2 ** 40; // userapps.MaxTotalBytes
const APP_ID_ALPHABET = 'abcdefghijklmnopqrstuvwxyz234567';
const APP_SETUP_INSTALLER = 'setup/setup.exe';
const APP_MAX_INSTALLERS = 50; // userapps.MaxInstallers
const APP_MAX_INSTALLERS_BYTES = 16 << 10;
const APP_MAX_SETUP_DEPTH = 8;
const APP_MULTI_PART = 'VaporOS takes an archive in one file. Unpack it on your computer and add the folder instead.';

const appList = (doc) => asList(asObj(doc).apps).map(asObj);
const findApp = (e, id) => appList(e.doc('apps')).find((x) => asStr(x.id) === id) || null;
const findPlace = (e, disk) => asList(e.doc('apps').places).map(asObj).find((p) => asStr(p.disk) === disk) || null;
const appRefuse = (status, reason) => jsonAnswer(status, { reason });
const appMissing = () => fail(404, 'no such app');
const appBusy = (x) => x.job !== null && x.job !== undefined;
const appGameRunning = (e) => appList(e.doc('apps')).some((x) => x.running === true);
const isCc = (s) => /\p{Cc}/u.test(s);
const suffixFold = (s, suf) => s.toLowerCase().endsWith(suf);
const isExe = (p) => suffixFold(p, '.exe');
const isArchive = (p) => ['.zip', '.7z', '.rar', '.iso'].some((x) => suffixFold(p, x));
const APP_PART_RES = [/\.part0*([2-9]|[1-9]\d+)\.rar$/i, /\.r\d\d$/i, /\.\d{3}$/i, /\.z\d\d$/i];
const isMultiPart = (name) => APP_PART_RES.some((re) => re.test(name));
// The sources' predicates (userapps.Installs, Unpacks).
const appInstalls = (src) => src === 'installer' || src === 'installer-archive';
const appUnpacks = (src) => src === 'archive' || src === 'installer-archive';
// appFilesDisk and appFilesDrive are x's files place (its place in a
// document from before files_disk).
const appFilesDisk = (x) => asStr(x.files_disk) || asStr(x.disk);
const appFilesDrive = (x) => (has(x, 'files_drive') ? x.files_drive : x.drive);
// appHasChecksums is userapps.HasChecksums: an .md5 list among the files,
// at most 2 folders deep and 1 MiB.
const appHasChecksums = (x) => asList(x.files).map(asObj).some((f) => suffixFold(asStr(f.path), '.md5') && asStr(f.path).split('/').length - 1 <= 2 && asNum(f.size) <= 1 << 20);
const isInstaller = (p) => isExe(p) || suffixFold(p, '.msi');
const pathDir = (p) => (p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '.');
const pathBase = (p) => p.slice(p.lastIndexOf('/') + 1);
const pathExt = (p) => {
  const b = pathBase(p);
  const i = b.lastIndexOf('.');
  return i < 0 ? '' : b.slice(i);
};

// appFakeID is the n-th id the fake gives: "anew" and n in base32.
export function appFakeID(n) {
  const b = Array(7).fill('a');
  for (let i = 6; i >= 0 && n > 0; i--) {
    b[i] = APP_ID_ALPHABET[n % 32];
    n = Math.floor(n / 32);
  }
  return 'anew' + b.join('');
}

let CRC_TABLE = null;
function crc32(s) {
  if (!CRC_TABLE) {
    CRC_TABLE = new Uint32Array(256);
    for (let i = 0; i < 256; i++) {
      let c = i;
      for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
      CRC_TABLE[i] = c >>> 0;
    }
  }
  let c = 0xffffffff;
  for (const b of new TextEncoder().encode(s)) c = CRC_TABLE[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

// appGameID is the game id prepare records for apps/<key>.
export function appGameID(key) {
  const appid = BigInt((crc32('apps/' + key) | 0x80000000) >>> 0);
  return ((appid << 32n) | 0x02000000n).toString();
}

// ---- userapps' rules (validate.go), in its words

function appCheckName(s) {
  if (s === '') return 'the name is empty';
  if (runeLen(s) > 60) return 'the name is longer than 60 characters';
  if (utf8Len(s) > 128) return 'the name is longer than 128 bytes';
  if (isCc(s)) return 'the name holds a control character';
  if (goTrim(s) !== s) return 'the name starts or ends with a space';
  return '';
}

function validComponent(c) {
  if (c === '' || utf8Len(c) > 255) return false;
  if (c[0] === '.' || c.endsWith(' ') || c.endsWith('.')) return false;
  return !Array.from(c).some((ch) => isCc(ch) || '\\/:*?"<>|'.includes(ch));
}

function appCheckRel(p, depth) {
  if (p === '') return 'empty path';
  if (utf8Len(p) > 4096) return 'path longer than 4096 bytes';
  const parts = p.split('/');
  if (parts.length > depth) return `${goQuote(p)} is more than ${depth} folders deep`;
  for (const c of parts) if (!validComponent(c)) return `${goQuote(p)}: the name ${goQuote(c)} is not allowed`;
  return '';
}

function appCheckUpload(p) {
  const err = appCheckRel(p, 16);
  if (err) return err;
  return suffixFold(p, '.vos-part') ? `${goQuote(p)} ends in .vos-part` : '';
}

function appCheckInstaller(p) {
  const err = appCheckUpload(p);
  if (err) return err;
  if (!p.split('/').every((c) => /^[A-Za-z0-9 ._()+[\]~'-]{1,128}$/.test(c))) return `the installer's path ${goQuote(p)} holds a character cmd would misread`;
  return isInstaller(p) ? '' : `${goQuote(p)} is not an .exe or .msi`;
}

const underFiles = (p) => p === 'files' || p.startsWith('files/');

function appCheckTarget(p, installs) {
  const err = appCheckRel(p, 40);
  if (err) return err;
  if (!isExe(p)) return `${goQuote(p)} is not an .exe`;
  if (p.toLowerCase().startsWith('pfx/drive_c/windows/')) return `${goQuote(p)} is part of Wine`;
  if (!p.startsWith('pfx/drive_c/') && !p.startsWith('files/')) return `${goQuote(p)} is not under pfx/drive_c/ or files/`;
  if (installs && underFiles(p)) return `${goQuote(p)} is part of the setup, not what it installed`;
  return '';
}

function appCheckWorkdir(p, installs) {
  if (p === '') return '';
  if (installs && underFiles(p)) return `${goQuote(p)} is part of the setup, not what it installed`;
  return appCheckRel(p, 40);
}

function appCheckArgs(args) {
  if (args.length > 16) return 'more than 16 arguments';
  for (const a of args) {
    if (a === '' || utf8Len(a) > 256) return 'an argument must be 1 to 256 bytes';
    if (/["%]/.test(a) || isCc(a)) return `the argument ${goQuote(a)} holds ", % or a control character`;
  }
  return '';
}

function appCheckFiles(source, files, installer) {
  if (files.length === 0 || files.length > 4096) return '1 to 4096 files';
  let total = 0;
  let exes = 0;
  const seen = new Set();
  const dirs = new Set();
  for (const f of files) {
    const err = appCheckUpload(f.path);
    if (err) return err;
    if (f.size < 0 || f.size > APP_TOTAL) return `${goQuote(f.path)}: bad size ${f.size}`;
    if ((total += f.size) > APP_TOTAL) return 'the files are larger than 1 TiB in all';
    const k = f.path.toLowerCase();
    if (seen.has(k) || dirs.has(k)) return `${goQuote(f.path)} is there twice, or is a folder too`;
    seen.add(k);
    for (let d = pathDir(k); d !== '.'; d = pathDir(d)) {
      if (seen.has(d)) return `${goQuote(f.path)} is in a folder that is also a file`;
      dirs.add(d);
    }
    if (isExe(f.path)) exes++;
  }
  switch (source) {
    case 'installer':
      if (!seen.has(installer.toLowerCase()) || !files.some((f) => f.path === installer)) return `the installer ${goQuote(installer)} is none of the files`;
      return appCheckInstaller(installer);
    case 'exe':
      if (files.length !== 1 || exes !== 1) return 'an .exe source is one .exe';
      break;
    case 'archive':
    case 'installer-archive': {
      if (files.length !== 1) return 'an archive source is one archive';
      const name = files[0].path;
      if (name.includes('/')) return `the archive ${goQuote(name)} is in a folder`;
      if (isMultiPart(name)) return APP_MULTI_PART;
      if (!isArchive(name)) return `${goQuote(name)} is not a .zip, .7z, .rar or .iso`;
      if (source === 'installer-archive' && name.toLowerCase() === 'setup') return `the archive may not be named ${goQuote(name)}`;
      break;
    }
    case 'folder':
      if (exes === 0) return 'the folder holds no .exe';
      break;
    default:
      return `unknown source ${goQuote(source)}`;
  }
  return installer !== '' ? 'only an installer source names an installer' : '';
}

// appRankInstallers is userapps.RankInstallers: shallowest first, then
// setup, install, any other, autorun and launcher last, then the most
// -N.bin parts beside it, then the largest, then the path's bytes.
function appRankInstallers(source, files) {
  const parts = new Map();
  for (const f of files) {
    const m = /^(.+)-\d+\.bin$/.exec(pathBase(f.path).toLowerCase());
    if (m) parts.set(pathDir(f.path) + '\0' + m[1], (parts.get(pathDir(f.path) + '\0' + m[1]) || 0) + 1);
  }
  const list = [];
  for (const f of files) {
    if (!isInstaller(f.path) || appCheckInstaller(f.path)) continue;
    const depth = f.path.split('/').length;
    if (source === 'installer-archive' && (!f.path.startsWith('setup/') || depth > APP_MAX_SETUP_DEPTH)) continue;
    const b = pathBase(f.path).toLowerCase();
    const stem = b.slice(0, b.lastIndexOf('.'));
    const cls = b.startsWith('setup') ? 0 : b.startsWith('install') ? 1 : b.startsWith('autorun') || b.startsWith('launcher') ? 3 : 2;
    list.push({ path: f.path, depth, cls, parts: parts.get(pathDir(f.path) + '\0' + stem) || 0, size: f.size });
  }
  list.sort((a, b) => a.depth - b.depth || a.cls - b.cls || b.parts - a.parts || b.size - a.size || (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
  let out = list.slice(0, APP_MAX_INSTALLERS).map((r) => r.path);
  while (out.length && utf8Len(JSON.stringify(out)) > APP_MAX_INSTALLERS_BYTES) out = out.slice(0, -1);
  return out;
}

// appSetupIn is userapps.SetupIn: a setup's request as the record holds
// it in the folder top, {files, inst} or {error}. The rules come first,
// in the request's own paths.
function appSetupIn(v, top) {
  const own = (v.files || []).map((f) => ({ path: f.path, size: f.size }));
  let inst = asStr(v.installer);
  const list = appRankInstallers('installer', own);
  if (inst !== '' && !list.includes(inst)) {
    return { error: appCheckFiles('installer', own, inst) || `${goQuote(inst)} is not an installer VaporOS can run` };
  }
  if (!list.length) {
    return { error: own.length ? 'no installer: none of the files is an .exe or .msi VaporOS can run' : '1 to 4096 files' };
  }
  if (inst === '') inst = list[0];
  const error = appCheckFiles('installer', own, inst);
  if (error) return { error };
  const deep = own.find((f) => f.path.split('/').length + 1 > 16);
  if (deep) return { error: `${goQuote(deep.path)} is more than 15 folders deep` };
  return { files: own.map((f) => ({ path: top + '/' + f.path, size: f.size })), inst: top + '/' + inst };
}

// appSetupDone adds the setup being added to x, every file of which is
// there (userapps.FinishSetup).
function appSetupDone(x) {
  const ad = asObj(x.adding);
  const files = asList(ad.files).map(asObj);
  const inst = asStr(ad.installer);
  const more = appRankInstallers('installer', files.map((f) => ({ path: asStr(f.path), size: asNum(f.size) }))).filter((p) => p !== inst);
  x.installers = [...asList(x.installers), inst, ...more];
  x.installer = inst;
  x.adding = null;
  if (asStr(ad.ready)) x.ready = [...asList(x.ready), { installer: inst, id: asStr(ad.ready) }];
  x.phase = 'install';
  x.error = '';
  x.used = asNum(x.used) + asNum(ad.bytes);
}

// appUploads counts the uploads under way, apps receiving and setups
// being added alike, and what those on disk still lack.
function appUploads(e, disk) {
  let n = 0;
  let lack = 0;
  for (const x of appList(e.doc('apps'))) {
    const ad = x.adding ? asObj(x.adding) : null;
    if (x.state !== 'receiving' && !ad) continue;
    n++;
    if (appFilesDisk(x) !== disk) continue;
    if (x.state === 'receiving') lack += Math.max(asNum(x.bytes) - asNum(x.received), 0);
    if (ad) lack += Math.max(asNum(ad.bytes) - asNum(ad.received), 0);
  }
  return { n, lack };
}

// appChunk is a chunk of an app's own file, or of the setup being added
// to it.
function appChunk(e, r, setup) {
  const ct = asStr(r.headers['content-type']).split(';')[0].trim().toLowerCase();
  if (ct !== 'application/octet-stream') return fail(415, 'send the bytes as application/octet-stream');
  const len = bodyLen(r.body);
  if (len > APP_MAX_CHUNK) return fail(413, 'a chunk is at most 16 MiB');
  const n = goInt(r.params.n);
  if (!(n >= 0)) return fail(404, 'no such file');
  const offset = goInt(r.query.get('offset'));
  if (!(offset >= 0)) return fail(400, 'offset must be the bytes already received');
  const x = findApp(e, r.params.id);
  if (!x) return e.w.appsGone[r.params.id] ? fail(410, 'this app was removed') : appMissing();
  if (setup && (!x.adding || asStr(asObj(x.adding).ready) !== '')) return appRefuse(409, 'no-setup');
  const up = setup ? asObj(x.adding) : x; // what counts the bytes
  const files = asList(up.files);
  if (n >= files.length) return fail(404, 'no such file');
  const file = asObj(files[n]);
  const size = asNum(file.size);
  const got = asNum(file.received);
  if (!setup && x.state !== 'receiving') return offset === size ? { received: size } : jsonAnswer(409, { received: size });
  if (offset !== got) return jsonAnswer(409, { received: got });
  if (offset + len > size) return fail(400, "these bytes go past the file's size");
  if (len === 0) return { received: got };
  if (asObj(appFilesDrive(x)).connected !== true) return appRefuse(409, 'drive-not-connected');
  file.received = got + len;
  up.received = asNum(up.received) + len;
  appsChanged(e);
  return { received: file.received };
}

// normalizeDisk is gamedrive.Normalize.
function normalizeDisk(d) {
  if (d === '/state') return '/var';
  if (d.startsWith('/mnt/')) return '/var/mnt' + d.slice('/mnt'.length);
  return d;
}

// ---- the fake

function appsAnswer(e) {
  return { ...e.doc('apps'), streaming: e.doc('sunshine').streaming === true };
}

function appsChanged(e) {
  e.emit('apps.state', appsAnswer(e));
}

function appLater(e, kind, id, ms) {
  e.schedule('app-step', ms, { kind, id });
}

// appVerify starts the check of x's files.
function appVerify(e, x) {
  x.job = { kind: 'verify', bytes: 0, total: asNum(x.bytes) };
  appLater(e, 'verify', asStr(x.id), APP_TICK);
}

function appRun(e, x) {
  x.running = true;
  appLater(e, 'run-end', asStr(x.id), x.phase === 'install' ? APP_INSTALL_RUN : APP_PLAY_RUN);
}

// appsSteamStarted is Steam's start: prepare adds the pending tiles.
function appsSteamStarted(e) {
  let added = false;
  for (const x of appList(e.doc('apps'))) {
    if (asObj(x.steam).status === 'pending') {
      x.steam = { status: 'added', gameid: appGameID(asStr(x.key)) };
      added = true;
    }
  }
  return added;
}

function appStep(e, kind, id) {
  if (kind === 'restart') {
    if (appsSteamStarted(e)) appsChanged(e);
    return;
  }
  const x = findApp(e, id);
  if (!x) return;
  const job = asObj(x.job);
  switch (kind) {
    case 'unpack': {
      if (job.kind !== 'unpack') return;
      // An unpack that knows only the bytes written (bsdtar without its
      // position) keeps saying total 0 until it ends.
      const known = asNum(job.total);
      const bytesOnly = 'total' in job && known === 0;
      const total = Math.max(known, 2 * asNum(x.bytes));
      // Slower, so a preset's card can be read before it ends.
      const steps = bytesOnly ? 20 * APP_UNPACK_STEPS : APP_UNPACK_STEPS;
      const done = Math.min(total, asNum(job.bytes) + Math.ceil(total / steps));
      x.job = { kind: 'unpack', bytes: done, total: bytesOnly ? 0 : total };
      if (done >= total && x.source === 'installer-archive') {
        // An installer's archive: ready to install, nothing scanned.
        x.state = 'ready';
        x.job = null;
        x.used = 2 * asNum(x.bytes);
        x.installers = [APP_SETUP_INSTALLER];
        x.installer = APP_SETUP_INSTALLER;
        x.checked = 'unchecked';
        x.damaged = [];
      } else if (done >= total) {
        x.state = 'ready';
        x.job = { kind: 'scan' };
        appLater(e, 'scan', id, APP_TICK);
      } else {
        appLater(e, 'unpack', id, APP_TICK);
      }
      break;
    }
    case 'scan': {
      if (job.kind !== 'scan') return;
      x.job = null;
      if (appInstalls(asStr(x.source))) {
        const cands = appInstalledCandidates(x);
        x.candidates = cands;
        x.used = 3 * asNum(x.bytes);
        if (!cands.length) {
          x.error = 'nothing-found';
          break;
        }
        x.phase = 'play';
        x.error = '';
        if (x.target === '') appAutoPick(x, cands, true);
        break;
      }
      const cands = appPortableCandidates(x);
      x.candidates = cands;
      x.used = (x.source === 'archive' ? 2 : 1) * asNum(x.bytes);
      x.error = '';
      if (!cands.length) x.error = 'nothing-found';
      else if (x.target === '') appAutoPick(x, cands, false);
      break;
    }
    case 'verify': {
      if (job.kind !== 'verify') return;
      const total = asNum(job.total);
      const done = Math.min(total, asNum(job.bytes) + Math.min(Math.ceil(total / APP_VERIFY_STEPS), APP_VERIFY_STEP));
      if (done < total) {
        x.job = { kind: 'verify', bytes: done, total };
        appLater(e, 'verify', id, APP_TICK);
        break;
      }
      x.job = null;
      x.damaged = [];
      x.checked = appHasChecksums(x) ? 'ok' : 'unchecked';
      break;
    }
    case 'fetch': {
      const ad = asObj(x.adding);
      if (job.kind !== 'fetch' || asStr(ad.ready) === '') return;
      const total = asNum(job.total);
      const done = Math.min(total, asNum(job.bytes) + Math.ceil(total / APP_FETCH_STEPS));
      ad.received = done;
      asObj(asList(ad.files)[0]).received = done;
      if (done < total) {
        x.job = { kind: 'fetch', bytes: done, total };
        appLater(e, 'fetch', id, APP_TICK);
        break;
      }
      x.job = null;
      appSetupDone(x);
      break;
    }
    case 'run-end':
      if (x.running !== true) return;
      x.running = false;
      if (x.phase === 'install') {
        x.job = { kind: 'scan' };
        appLater(e, 'scan', id, APP_TICK);
      }
      break;
    default:
      return;
  }
  appsChanged(e);
}

function resumeApps(e) {
  for (const x of appList(e.doc('apps'))) {
    const kind = asObj(x.job).kind;
    if (kind === 'unpack') appLater(e, 'unpack', asStr(x.id), APP_TICK);
    else if (kind === 'scan') appLater(e, 'scan', asStr(x.id), APP_TICK);
    else if (kind === 'verify') appLater(e, 'verify', asStr(x.id), APP_TICK);
    else if (kind === 'fetch') appLater(e, 'fetch', asStr(x.id), APP_TICK);
    else if (x.running === true) appRun(e, x);
  }
}

// bootApps is Apps after a restart: no tile runs any more.
function bootApps(docs) {
  for (const x of appList(docs.apps)) x.running = false;
}

function appAutoPick(x, cands, installed) {
  let pick = null;
  if (installed) {
    for (const c of cands.map(asObj)) {
      if (c.from !== 'start-menu') continue;
      if (pick) return;
      pick = c;
    }
  } else if (cands.length === 1) {
    pick = asObj(cands[0]);
  }
  if (pick) {
    x.target = pick.target;
    x.workdir = pick.workdir;
    x.args = clone(pick.args);
  }
}

const APP_EXCLUDED = ['unins', 'uninstall', 'vcredist', 'vc_redist', 'dxsetup', 'dotnet', 'ue4prereqsetup',
  'dxwebsetup', 'directx', 'oalinst', 'physx', 'ueprereqsetup', 'windowsdesktop-runtime', 'ndp4',
  'easyanticheat', 'beservice', 'crashreportclient', 'crashpad_handler'];
const appExcluded = (p) => {
  const b = pathBase(p).toLowerCase();
  return APP_EXCLUDED.some((pre) => b.startsWith(pre)) || b.includes('crashhandler');
};
const appCandidate = (target, label, from) => ({ target, workdir: pathDir(target), args: [], label, from });

function appPortableCandidates(x) {
  const files = asList(x.files).map(asObj);
  if (x.source === 'archive' && files.length === 1) {
    const p = asStr(files[0].path);
    const dir = p.slice(0, p.length - pathExt(p).length);
    return [appCandidate(`files/${dir}/${dir}.exe`, dir, 'files')];
  }
  const paths = files.map((f) => asStr(f.path)).filter((p) => isExe(p) && !appExcluded(p)).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  return paths.slice(0, 50).map((p) => appCandidate('files/' + p, pathBase(p).slice(0, pathBase(p).length - pathExt(p).length), 'files'));
}

function appInstalledCandidates(x) {
  let dir = Array.from(asStr(x.name)).filter((ch) => ch >= ' ' && !'\\/:*?"<>|'.includes(ch)).join('').replace(/^[ .]+|[ .]+$/g, '');
  if (!dir) dir = 'App';
  return [appCandidate(`pfx/drive_c/Program Files (x86)/${dir}/${dir}.exe`, asStr(x.name), 'start-menu')];
}

const bodyLen = (b) => (b == null ? 0 : typeof b === 'string' ? utf8Len(b) : b.byteLength ?? b.length ?? 0);
const goInt = (s) => (s !== null && /^[+-]?\d{1,18}$/.test(s) ? Number(s) : NaN);

const APPS = [
  ['GET', '/apps', AUTHED, function () {
    return { ...appsAnswer(this), local: true };
  }],
  ['POST', '/apps', AUTHED, function (r) {
    const b = readJSON(r.body, { name: 'string', source: 'string', disk: 'string', files_disk: 'string', files: 'files', installer: 'string' });
    if (b.error) return fail(400, b.error);
    const v = b.v;
    const name = goTrim(asStr(v.name));
    const bad = appCheckName(name);
    if (bad) return fail(400, bad);
    const source = asStr(v.source);
    const files = (v.files || []).map((f) => ({ path: f.path, size: f.size }));
    let inst = asStr(v.installer);
    let installers = [];
    if (source === 'installer') {
      installers = appRankInstallers(source, files);
      if (inst !== '' && !installers.includes(inst)) return fail(400, appCheckFiles(source, files, inst) || `${goQuote(inst)} is not an installer VaporOS can run`);
      if (!installers.length) return fail(400, 'no installer: none of the files is an .exe or .msi VaporOS can run');
      if (inst === '') inst = installers[0];
    }
    const err = appCheckFiles(source, files, inst);
    if (err) return fail(400, err);
    const disk = normalizeDisk(asStr(v.disk));
    const place = disk ? findPlace(this, disk) : null;
    if (!place) return fail(400, `${goQuote(asStr(v.disk))} is no drive apps can go on`);
    let filesDisk = disk;
    let filesPlace = place;
    if (asStr(v.files_disk) !== '') {
      filesDisk = normalizeDisk(asStr(v.files_disk));
      if (filesDisk !== disk && !appInstalls(source)) return fail(400, "only an installer's files may be kept on another drive");
      filesPlace = filesDisk ? findPlace(this, filesDisk) : null;
      if (!filesPlace) return fail(400, `${goQuote(asStr(v.files_disk))} is no drive apps can go on`);
    }
    const doc = this.doc('apps');
    const total = files.reduce((n, f) => n + f.size, 0);
    const { n: receiving, lack } = appUploads(this, filesDisk);
    if (receiving >= Math.max(asNum(asObj(doc.limits).receiving), 1)) return appRefuse(409, 'too-many');
    if (doc.proton !== true) return appRefuse(409, 'no-proton');
    if (place.ok !== true) return jsonAnswer(409, { reason: 'drive', disk });
    if (filesPlace.ok !== true) return jsonAnswer(409, { reason: 'drive', disk: filesDisk });
    const need = (appUnpacks(source) ? 2 * total : total) + lack;
    const free = asNum(filesPlace.free);
    if (need > free) return jsonAnswer(507, { code: 'no-space', need, free, disk: filesDisk });
    let id = '';
    for (let n = 1; id === '' || findApp(this, id) || this.w.appsGone[id]; n++) id = appFakeID(n);
    const x = {
      id, key: id, name, kind: 'windows', source, disk, drive: { label: asStr(place.label), connected: true },
      files_disk: filesDisk, files_drive: { label: asStr(filesPlace.label), connected: true },
      state: 'receiving', phase: appInstalls(source) ? 'install' : 'play', error: '',
      files: files.map((f) => ({ path: f.path, size: f.size, received: 0 })), bytes: total, received: 0,
      installer: inst, installers, checked: '', damaged: [], target: '', workdir: '', args: [], candidates: [], used: 0,
      steam: { status: 'pending' }, running: false, job: null, adding: null, ready: [],
    };
    doc.apps = [...asList(doc.apps), x];
    filesPlace.free = Math.max(asNum(filesPlace.free) - total, 0);
    appsChanged(this);
    return jsonAnswer(201, x);
  }],
  ['POST', '/apps/restart-steam', AUTHED, function () {
    if (appGameRunning(this)) return appRefuse(409, 'game-running');
    const st = asStr(this.doc('display').state);
    const restarting = st === 'gaming' || st === 'streaming';
    if (restarting) appLater(this, 'restart', '', APP_RESTART);
    return { restarting };
  }],
  ['PUT', '/apps/{id}/files/{n}', AUTHED, function (r) {
    return appChunk(this, r, false);
  }],
  ['PUT', '/apps/{id}/setup/files/{n}', AUTHED, function (r) {
    return appChunk(this, r, true);
  }],
  ['POST', '/apps/{id}/setup', AUTHED, function (r) {
    const b = readJSON(r.body, { files: 'files', installer: 'string', ready: 'string' });
    if (b.error) return fail(400, b.error);
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    if (!appInstalls(asStr(x.source))) return fail(400, `${asStr(x.name)} has no installer: only an app that installs takes a setup`);
    if (x.state !== 'ready') return appRefuse(409, 'not-ready');
    if (x.adding) return appRefuse(409, 'adding');
    // A ready-made setup: its one file, which the engine downloads in steps.
    const ready = asStr(b.v.ready);
    if (ready !== '') {
      const rd = asList(this.doc('apps').ready).map(asObj).find((m) => asStr(m.id) === ready);
      if ((b.v.files || []).length || asStr(b.v.installer) !== '') return fail(400, 'a ready-made setup comes with no files');
      if (!rd) return fail(400, `${goQuote(ready)} is no ready-made setup`);
      b.v.files = [{ path: asStr(rd.file), size: asNum(rd.size) }];
      b.v.installer = asStr(rd.file);
    }
    const bad = appSetupIn(b.v, 'added-999');
    if (bad.error) return fail(400, bad.error);
    const doc = this.doc('apps');
    const filesDisk = appFilesDisk(x);
    const place = findPlace(this, filesDisk);
    const { n: receiving, lack } = appUploads(this, filesDisk);
    if (appBusy(x)) return appRefuse(409, 'busy');
    if (asObj(appFilesDrive(x)).connected !== true || !place) return appRefuse(409, 'drive-not-connected');
    if (receiving >= Math.max(asNum(asObj(doc.limits).receiving), 1)) return appRefuse(409, 'too-many');
    let top = '';
    for (let n = 1; top === ''; n++) {
      top = `added-${n}`;
      if (asList(x.installers).some((p) => asStr(p).startsWith(top + '/'))) top = '';
    }
    const { files, inst } = appSetupIn(b.v, top);
    const total = files.reduce((n, f) => n + f.size, 0);
    const need = total + lack;
    const free = asNum(place.free);
    if (need > free) return jsonAnswer(507, { code: 'no-space', need, free, disk: filesDisk });
    x.adding = { folder: top, files: files.map((f) => ({ path: f.path, size: f.size, received: 0 })), bytes: total, received: 0, installer: inst, ready, error: '' };
    place.free = Math.max(asNum(place.free) - total, 0);
    if (ready !== '') {
      x.job = { kind: 'fetch', bytes: 0, total };
      appLater(this, 'fetch', asStr(x.id), APP_TICK);
    }
    appsChanged(this);
    return jsonAnswer(201, x);
  }],
  ['POST', '/apps/{id}/setup/fetch', AUTHED, function (r) {
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    const ad = asObj(x.adding);
    if (asStr(ad.ready) === '') return appRefuse(409, 'no-setup');
    if (appBusy(x)) return appRefuse(409, 'busy');
    ad.error = '';
    x.job = { kind: 'fetch', bytes: asNum(ad.received), total: asNum(ad.bytes) };
    appLater(this, 'fetch', asStr(x.id), APP_TICK);
    appsChanged(this);
    return x;
  }],
  ['POST', '/apps/{id}/setup/finish', AUTHED, function (r) {
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    if (!x.adding || asStr(asObj(x.adding).ready) !== '') return x;
    if (appBusy(x)) return appRefuse(409, 'busy');
    if (asList(asObj(x.adding).files).map(asObj).some((f) => asNum(f.received) < asNum(f.size))) return appRefuse(409, 'incomplete');
    appSetupDone(x);
    appsChanged(this);
    return x;
  }],
  ['DELETE', '/apps/{id}/setup', AUTHED, function (r) {
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    if (!x.adding) return appRefuse(409, 'no-setup');
    if (appBusy(x) && asObj(x.job).kind !== 'fetch') return appRefuse(409, 'busy'); // a cancel stops its download
    const place = findPlace(this, appFilesDisk(x));
    if (place) place.free = asNum(place.free) + asNum(asObj(x.adding).bytes);
    x.adding = null;
    x.job = null;
    appsChanged(this);
    return x;
  }],
  ['POST', '/apps/{id}/finish', AUTHED, function (r) {
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    if (x.state !== 'receiving') return x;
    if (appBusy(x)) return appRefuse(409, 'busy');
    if (asList(x.files).some((f) => asNum(asObj(f).received) < asNum(asObj(f).size))) return appRefuse(409, 'incomplete');
    const id = asStr(x.id);
    x.state = 'ready';
    x.error = '';
    if (asNum(x.used) === 0) x.used = x.bytes; // the uploads' bytes until a scan counts them all
    if (appUnpacks(asStr(x.source))) {
      x.state = 'unpacking';
      x.job = { kind: 'unpack' };
      appLater(this, 'unpack', id, APP_TICK);
    } else if (!appInstalls(asStr(x.source))) {
      x.job = { kind: 'scan' };
      appLater(this, 'scan', id, APP_TICK);
    } else if (appHasChecksums(x)) {
      x.checked = '';
      x.damaged = [];
      appVerify(this, x);
    } else {
      x.checked = 'unchecked';
      x.damaged = [];
    }
    appsChanged(this);
    return x;
  }],
  ['PUT', '/apps/{id}', AUTHED, function (r) {
    const b = readJSON(r.body, { name: 'string', target: 'string', workdir: 'string', args: 'strings', phase: 'string', installer: 'string' });
    if (b.error) return fail(400, b.error);
    const v = b.v;
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    if (appBusy(x)) return appRefuse(409, 'busy');
    const y = { ...x };
    if (v.name !== undefined) {
      const name = goTrim(v.name);
      const bad = appCheckName(name);
      if (bad) return fail(400, 'name: ' + bad);
      y.name = name;
    }
    const installs = appInstalls(asStr(x.source));
    if (v.installer !== undefined && !installs) return fail(400, `installer: ${asStr(x.name)} has no installer`);
    if (v.phase === 'install' && !installs) return fail(400, 'phase: only an installer runs again');
    if ((v.target !== undefined || v.workdir !== undefined || v.args !== undefined || v.installer !== undefined || v.phase !== undefined) && x.state !== 'ready') return appRefuse(409, 'not-ready');
    if (v.installer !== undefined) {
      if (!asList(x.installers).includes(v.installer)) return fail(400, `installer: ${goQuote(v.installer)} is none of its installers`);
      y.installer = v.installer;
    }
    if (v.target !== undefined) {
      const t = v.target;
      const cand = asList(x.candidates).map(asObj).find((c) => asStr(c.target) === t);
      if (t === '') {
        y.target = '';
        y.workdir = '';
      } else if (cand) {
        y.target = t;
        y.workdir = cand.workdir;
        y.error = '';
        if (v.args === undefined) y.args = clone(cand.args);
      } else {
        const err = appCheckTarget(t, installs);
        if (err) return fail(400, 'target: ' + err);
        y.target = t;
        y.workdir = pathDir(t);
        y.error = '';
        if (v.args === undefined) y.args = [];
      }
    }
    if (v.workdir !== undefined) {
      const err = appCheckWorkdir(v.workdir, installs);
      if (err) return fail(400, 'workdir: ' + err);
      y.workdir = v.workdir;
    }
    if (v.args !== undefined) {
      const err = appCheckArgs(v.args);
      if (err) return fail(400, 'arguments: ' + err);
      y.args = clone(v.args);
    }
    if (v.phase !== undefined) {
      if (v.phase === 'install') {
        if (!installs) return fail(400, 'phase: only an installer runs again');
        y.phase = 'install';
        y.error = '';
      } else if (v.phase === 'play') {
        y.phase = 'play';
      } else {
        return fail(400, `phase: ${goQuote(v.phase)} is none`);
      }
    }
    Object.assign(x, y);
    // An app added before checks runs its installer again: checked first.
    if (x.phase === 'install' && x.state === 'ready' && x.checked === '' && installs) appVerify(this, x);
    appsChanged(this);
    return x;
  }],
  ['POST', '/apps/{id}/scan', AUTHED, function (r) {
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    if (x.state !== 'ready') return appRefuse(409, 'not-ready');
    if (x.running === true) return appRefuse(409, 'running');
    if (appBusy(x)) return appRefuse(409, 'busy');
    let cands = asList(x.candidates);
    if (!cands.length) {
      if (!appInstalls(asStr(x.source))) cands = appPortableCandidates(x);
      else if (x.phase === 'play') cands = appInstalledCandidates(x);
    }
    x.candidates = cands;
    if (x.target === '' && x.phase === 'play') appAutoPick(x, cands, appInstalls(asStr(x.source)));
    x.error = cands.length ? '' : 'nothing-found';
    appsChanged(this);
    return x;
  }],
  ['POST', '/apps/{id}/verify', AUTHED, function (r) {
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    if (!appInstalls(asStr(x.source))) return fail(400, `${asStr(x.name)} has no installer to check`);
    if (x.state !== 'ready') return appRefuse(409, 'not-ready');
    if (x.running === true) return appRefuse(409, 'running');
    if (asObj(appFilesDrive(x)).connected !== true) return appRefuse(409, 'drive-not-connected');
    if (appBusy(x)) return appRefuse(409, 'busy');
    x.checked = '';
    x.damaged = [];
    if (appHasChecksums(x) || x.source === 'installer-archive') appVerify(this, x);
    else x.checked = 'unchecked';
    appsChanged(this);
    return x;
  }],
  ['POST', '/apps/{id}/start', AUTHED, function (r) {
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    if (this.doc('sunshine').streaming !== true) return appRefuse(409, 'not-streaming');
    if (asObj(x.steam).status !== 'added') return appRefuse(409, 'not-in-steam-yet');
    if (appGameRunning(this)) return appRefuse(409, 'game-running');
    appRun(this, x);
    appsChanged(this);
    return { started: true };
  }],
  ['POST', '/apps/{id}/readd', AUTHED, function (r) {
    const x = findApp(this, r.params.id);
    if (!x) return appMissing();
    if (asObj(x.steam).status !== 'deleted') return appRefuse(409, 'not-deleted');
    if (appBusy(x)) return appRefuse(409, 'busy');
    const key = asStr(x.key);
    const i = key.indexOf('-');
    const n = i < 0 ? 0 : Number(key.slice(i + 1)) || 0;
    x.key = `${asStr(x.id)}-${n + 1}`;
    x.steam = { status: 'pending' };
    appsChanged(this);
    return x;
  }],
  ['DELETE', '/apps/{id}', AUTHED, function (r) {
    const id = r.params.id;
    const x = findApp(this, id);
    if (!x) return appMissing();
    if (x.running === true) return appRefuse(409, 'running');
    if (appBusy(x) && asObj(x.job).kind !== 'verify' && asObj(x.job).kind !== 'fetch') return appRefuse(409, 'busy'); // a removal stops a check or a download
    const doc = this.doc('apps');
    doc.apps = asList(doc.apps).filter((y) => asStr(asObj(y).id) !== id);
    const p = findPlace(this, appFilesDisk(x));
    if (p) p.free = asNum(p.free) + Math.max(asNum(x.used), asNum(x.received));
    this.w.appsGone[id] = true;
    appsChanged(this);
    return {};
  }],
];

const route = (fake) => ([method, path, access, h]) => ({ method, path, access, h, fake });

// The routes vosd serves, in the order it registers them: the core, then
// the display and the machine always, the installer on the live ISO, the
// rest installed (internal/daemon/daemon.go).
const ROUTES_OS = [
  ...CORE.map(route(false)),
  ...[...SYSTEM, ...DISPLAY, ...UPDATE, ...SUNSHINE, ...STORAGE, ...POWER, ...STATUS, ...EXTENSIONS, ...APPS].map(route(true)),
];
const ROUTES_INSTALLER = [...CORE.map(route(false)), ...[...SYSTEM, ...DISPLAY, ...INSTALL].map(route(true))];

// streamAnswer is GET /status stream: the display's session, which is the
// session.begin payload with its screen (Sunshine's session when no
// session.begin came), without the screen while display.ui_scaling is false.
function streamAnswer(begin, sunSession, disp) {
  if (!isObj(begin)) return sunSession;
  if (has(begin, 'screen') && disp.ui_scaling === false) {
    const s = { ...begin };
    delete s.screen;
    return s;
  }
  return begin;
}

// restartReasons is daemon.restartFor.
function restartReasons(up, disp) {
  const reasons = [];
  const next = asObj(up.next_boot);
  if (asStr(next.version) !== '') {
    reasons.push({ kind: compareVersions(asStr(next.version), asStr(up.booted)) > 0 ? 'update' : 'rollback', version: next.version });
  }
  if (disp.reboot_needed === true) reasons.push({ kind: 'display' });
  return { needed: reasons.length > 0, reasons };
}

function adoptHint(library, hadGames, registered, pending) {
  const games = hadGames ? ' Its installed games appear in Steam without downloading.' : '';
  if (registered) return `${library} is one of Steam's game libraries.${games}`;
  if (pending) {
    return (
      `VaporOS adds ${library} to Steam's game libraries the next time Steam is not running (at the latest after a restart).${games} ` +
      `To use it right away, open Steam > Settings > Storage > Add Drive and choose ${library}.`
    );
  }
  return `In Steam, open Settings > Storage > Add Drive and choose ${library}.${games}`;
}

// joinPath is path.Join for an absolute base.
function joinPath(base, rel) {
  const out = [];
  for (const seg of `${base}/${rel}`.split('/')) {
    if (!seg || seg === '.') continue;
    if (seg === '..') out.pop();
    else out.push(seg);
  }
  return '/' + out.join('/');
}

Engine.prototype.uuid = function () {
  const h = hex(this.random(16)).toUpperCase();
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
};

// ---------- the transport (globalThis.vosTransport) ----------

// bodyOf is a fetch body as the engine takes it: text, or the bytes of a
// Blob or buffer (an upload's chunk).
async function bodyOf(b) {
  if (typeof b === 'string') return b;
  if (typeof Blob !== 'undefined' && b instanceof Blob) return new Uint8Array(await b.arrayBuffer());
  if (b instanceof ArrayBuffer) return new Uint8Array(b);
  if (ArrayBuffer.isView(b)) return new Uint8Array(b.buffer, b.byteOffset, b.byteLength);
  return String(b);
}

// transport is {fetch, EventSource} over an engine, for core/api.js and
// core/live.js: /api/v1 goes to the engine, anything else to the real
// fetch. Cookies live in the engine's client jar (the demo's one browser).
export function transport(engine, { base = 'http://vapor.local/' } = {}) {
  const jar = engine.s.client.cookies;
  const cookieHeader = () =>
    Object.entries(jar)
      .map(([k, v]) => `${k}=${v}`)
      .join('; ');
  const setCookies = (list) => {
    for (const c of list || []) {
      const [pair] = c.split(';');
      const i = pair.indexOf('=');
      const name = pair.slice(0, i);
      if (/;\s*Max-Age=(0|-)/i.test(c) || pair.slice(i + 1) === '') delete jar[name];
      else jar[name] = pair.slice(i + 1);
    }
  };
  const here = () => (typeof location !== 'undefined' ? location.href : base);
  const later = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

  async function fetchFn(input, init = {}) {
    const req = typeof Request !== 'undefined' && input instanceof Request ? input : null;
    const url = new URL(req ? req.url : String(input), here());
    if (!url.pathname.startsWith(PREFIX + '/')) return globalThis.fetch(input, init);
    const method = String(init.method || (req && req.method) || 'GET').toUpperCase();
    const headers = {};
    new Headers(init.headers || (req && req.headers) || {}).forEach((v, k) => (headers[k] = v));
    headers.cookie = cookieHeader();
    const body = init.body !== undefined && init.body !== null ? await bodyOf(init.body) : req ? await req.text() : undefined;
    await later(engine.latency(method, url.pathname));
    const res = engine.handle({ method, path: url.pathname + url.search, headers, body });
    if (!res) throw new TypeError('Failed to fetch');
    setCookies(res.headers['set-cookie']);
    const h = new Headers();
    for (const [k, v] of Object.entries(res.headers)) if (k !== 'set-cookie') h.set(k, v);
    h.set('date', new Date(engine.now()).toUTCString());
    return new Response(res.body === '' ? null : res.body, { status: res.status, headers: h });
  }

  class FakeEventSource extends EventTarget {
    constructor(url, init = {}) {
      super();
      this.url = new URL(String(url), here()).href;
      this.withCredentials = !!init.withCredentials;
      this.readyState = 0;
      this.onopen = null;
      this.onmessage = null;
      this.onerror = null;
      this.stream = null;
      this.retry = 3000;
      this.timer = setTimeout(() => this.connect(), 0);
    }

    fire(type) {
      const e = new Event(type);
      this.dispatchEvent(e);
      const fn = this['on' + type];
      if (typeof fn === 'function') fn.call(this, e);
    }

    deliver(topic, data) {
      if (this.readyState !== 1) return;
      const e = new MessageEvent(topic, { data, origin: new URL(this.url).origin, lastEventId: '' });
      this.dispatchEvent(e);
      if (topic === 'message' && typeof this.onmessage === 'function') this.onmessage.call(this, e);
    }

    connect() {
      this.timer = 0;
      if (this.readyState === 2) return;
      const url = new URL(this.url);
      const out = engine.openStream({ path: url.pathname + url.search, headers: { cookie: cookieHeader() } });
      if (!out) {
        // The box is down: the browser keeps trying.
        this.readyState = 0;
        this.fire('error');
        this.timer = setTimeout(() => this.connect(), this.retry);
        return;
      }
      if (out.answer) {
        setCookies(out.answer.headers['set-cookie']);
        // Refused: the connection fails for good.
        this.readyState = 2;
        this.fire('error');
        return;
      }
      const st = out.stream;
      this.stream = st;
      this.readyState = 1;
      this.fire('open');
      for (const ev of st.replay) this.deliver(ev.topic, ev.data);
      st.onevent = (ev) => setTimeout(() => this.stream === st && this.deliver(ev.topic, ev.data), 0);
      st.onend = () => {
        if (this.stream !== st || this.readyState === 2) return;
        this.stream = null;
        this.readyState = 0;
        this.fire('error');
        this.timer = setTimeout(() => this.connect(), this.retry);
      };
    }

    close() {
      this.readyState = 2;
      clearTimeout(this.timer);
      if (this.stream) this.stream.close();
      this.stream = null;
    }
  }
  FakeEventSource.CONNECTING = 0;
  FakeEventSource.OPEN = 1;
  FakeEventSource.CLOSED = 2;

  return { fetch: fetchFn, EventSource: FakeEventSource };
}
