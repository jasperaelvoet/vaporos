// messages.js: an API error → words (T5). Match the endpoint, the status and
// a known part of the server's text; else the server's text, capitalised;
// never a JSON decode error. Pure; jstest pins each row.

import { capitalize, fill } from './copy.js';

export const NETWORK = "Can't reach VaporOS. Check that it's on and on your network.";
export const DECODE = "That didn't work. Reload the page and try again.";

// RULES: [method or '*', path pattern, status or 0, substring or '', copy].
// Paths are matched with {x} as one segment; copy may use <v>, <name>,
// <label> and <n> from the vars given to messageFor.
const RULES = [
  ['*', '/sunshine*', 503, '', 'Streaming is starting. Try again in a few seconds.'],
  ['POST', '/sunshine/pair', 400, 'pairing failed', "That PIN didn't work. Check Moonlight and try again."],
  ['POST', '/sunshine/pair', 409, 'no device is waiting', "Moonlight isn't waiting any more. Start pairing again in Moonlight."],
  ['POST', '/sunshine/pair', 409, 'devices are waiting', 'More than one device is waiting. Choose the one that shows this PIN.'],
  ['POST', '/sunshine/pair', 400, 'kind must be', 'Choose what it is from the list, or leave it on Automatic.'],
  ['POST', '/sunshine/pair', 502, '', "Moonlight didn't finish pairing. Start again in Moonlight."],
  ['*', '/sunshine*', 502, '', "The stream server isn't answering. Restart streaming, or check the log."],
  ['DELETE', '/sunshine/clients/{x}', 404, '', '<name> was already unpaired.'],
  ['PUT', '/sunshine/settings', 500, 'did not restart', "Saved, but streaming didn't restart. Restart it below."],
  ['POST', '/sunshine/end-stream', 409, '', 'Nothing is streaming right now.'],
  ['POST', '/update/check', 502, '', "Couldn't reach the update server. Check the PC's internet connection."],
  ['POST', '/update/stage', 409, '', 'An update is already running.'],
  ['POST', '/update/activate', 409, 'still being installed', 'Wait for the update to finish.'],
  ['POST', '/update/activate', 409, 'no update is staged', "There's no update waiting. Check again."],
  ['POST', '/update/activate', 409, 'no longer bootable', "Version <v> can't start any more. Download it again."],
  ['POST', '/update/rollback', 409, 'failed to start before', "Version <v> didn't start before, so VaporOS won't go back to it."],
  ['POST', '/update/rollback', 409, 'used up its boot attempts', "Version <v> couldn't start, so you can't go back to it."],
  ['POST', '/update/rollback', 409, 'has nothing bootable', "There's no earlier version to go back to."],
  ['POST', '/update/cancel', 409, '', "The update can't be stopped now."],
  ['POST', '/display/modes', 400, 'too small', 'Too small: use at least 320 × 200.'],
  ['POST', '/display/modes', 400, 'too large', 'Too large: use at most 8192 wide or high.'],
  ['POST', '/display/modes', 400, 'refresh outside', 'Use 24 to 240 Hz.'],
  ['POST', '/display/modes', 400, 'pixel clock', 'Too much for the virtual screen: try a lower refresh rate.'],
  ['POST', '/display/modes', 400, 'line rate', 'Too much for the virtual screen: try a lower refresh rate.'],
  ['POST', '/display/modes', 400, 'never offered', "4096 × 2160 can't be used; try 3840 × 2160."],
  ['PUT', '/display/settings', 409, 'no supported GPU', 'Needs a supported graphics card.'],
  ['PUT', '/display/settings', 400, 'not a DP or HDMI', "That port can't be used."],
  ['PUT', '/display/screens/{x}', 404, '', "VaporOS doesn't know this device's screen any more. Reload the page."],
  ['PUT', '/display/screens/{x}', 400, 'kind must be', 'Choose what it is from the list.'],
  ['PUT', '/display/screens/{x}', 400, 'size must be', 'Use a size from 40% to 250%.'],
  ['PUT', '/power', 502, '', "Couldn't switch the power plan. Try again in a moment."],
  ['PUT', '/power', 409, 'does not offer', "This PC doesn't offer that power plan."],
  ['POST', '/storage/libraries', 404, '', "That drive isn't connected any more. Press Rescan."],
  ['POST', '/storage/libraries', 500, '', "Couldn't mount <label>: <reason>"],
  ['DELETE', '/storage/libraries/{x}', 409, '', '<label> is in use. Quit the game running from it, then try again.'],
  ['PUT', '/system/hostname', 400, 'reserved', '"localhost" is reserved. Pick another name.'],
  ['PUT', '/system/hostname', 400, '', 'Use 1–63 lowercase letters, digits or dashes, not starting or ending with a dash.'],
  ['POST', '/auth/password', 403, '', "That's not the current password."],
  ['POST', '/extensions/{x}', 403, 'needs the admin password', 'Enter the VaporOS password.'],
  ['PUT', '/extensions/{x}/settings', 403, 'needs the admin password', 'Enter the VaporOS password.'],
  ['POST', '/extensions/{x}', 403, '', "That's not the VaporOS password."],
  ['PUT', '/extensions/{x}/settings', 403, '', "That's not the VaporOS password."],
  ['POST', '/extensions/{x}', 503, '', 'VaporOS is busy checking other passwords. Try again in a moment.'],
  ['PUT', '/extensions/{x}/settings', 503, '', 'VaporOS is busy checking other passwords. Try again in a moment.'],
  ['POST', '/auth/login', 401, '', "That password isn't right."],
  ['POST', '/auth/login', 503, '', 'VaporOS is busy checking other sign-ins. Try again in a moment.'],
  ['POST', '/auth/setup', 403, '', "That setup code isn't right. Use the code on the screen connected to the PC."],
  ['POST', '/install/reboot', 409, '', 'The install is still running.'],
  ['*', '/apps*', 503, '', "VaporOS can't read its list of apps right now. Try again in a moment."],
  ['POST', '/apps', 403, 'only from the local network', 'Apps can only be added from your home network.'],
  ['PUT', '/apps/{x}/files/{x}', 403, 'only from the local network', 'Apps can only be added from your home network.'],
  ['POST', '/apps/{x}/setup', 403, 'only from the local network', 'Setups can only be added from your home network.'],
  ['PUT', '/apps/{x}/setup/files/{x}', 403, 'only from the local network', 'Setups can only be added from your home network.'],
  ['POST', '/apps/{x}/setup', 400, 'no ready-made setup', "VaporOS doesn't have that setup any more. Reload this page."],
  ['POST', '/apps/{x}/setup', 400, 'no installer', "There's no .exe or .msi among these files. Choose the installer too."],
  ['PUT', '/apps/{x}', 400, 'part of wine', "That's part of Wine, not the app. Choose the app's own .exe."],
  ['PUT', '/apps/{x}', 400, 'arguments:', "VaporOS can't pass these arguments. Use at most 16 words, without % or control characters."],
  ['PUT', '/apps/{x}', 400, 'target:', "VaporOS can't start that program. Use an .exe under pfx/drive_c/ or files/."],
  ['PUT', '/apps/{x}/files/{x}', 410, '', 'This app was removed.'],
  ['*', '/apps/{x}*', 404, '', "This app isn't in VaporOS any more."],
];

// APPS: the codes Apps refuses with ({"reason"} or {"code"}, docs/CONTRACTS.md).
const APPS = {
  'too-many': 'Two uploads are running already. Add this one once one of them is done.',
  adding: 'A setup is being added to it already. Finish that one, or cancel it.',
  'no-setup': "That setup isn't being added any more.",
  'no-proton': "Apps need CachyOS Proton, which isn't ready. Check Extensions.",
  drive: "That drive can't take apps right now. Choose another one.",
  'no-space': 'The drive is out of space. Free up space, then try again.',
  incomplete: 'Some files are still missing. Choose them to go on.',
  'not-streaming': 'Start a stream in Moonlight first, then press Start.',
  'not-in-steam-yet': "Its tile isn't in Steam yet. Restart Steam first.",
  'game-running': 'A game is running. Quit it first.',
  running: "It's running. Quit it in Steam first.",
  'not-ready': "It isn't set up yet.",
  'not-deleted': 'Its tile is still in Steam.',
  busy: 'VaporOS is still working on this app. Try again in a moment.',
  'drive-not-connected': "Its drive isn't connected. Connect it, then go on.",
  'files-missing': 'Its files are missing from its drive. Remove it and add it again.',
};

// {x} is one segment and * anything after.
function pathMatches(pattern, path) {
  path = String(path || '').split('?')[0];
  const re = pattern.split('{x}').map((s) => s.replace(/[.+?^$()|[\]\\]/g, '\\$&').replace(/\*/g, '.*')).join('[^/]+');
  return new RegExp(`^${re}$`).test(path);
}

// isDecodeError spots the server's words for a body it could not read.
function isDecodeError(text) {
  return /bad request body|invalid character|cannot unmarshal|unexpected end of JSON|json:/i.test(text);
}

// messageFor turns an error into copy. err is an ApiError-like
// {status, message, retryAfter}; status 0 is a network failure.
// req is {method, path}; vars fills placeholders in the copy.
export function messageFor(err, req = {}, vars = {}) {
  const status = Number(err?.status) || 0;
  const text = String(err?.message ?? '');
  if (status === 0) return NETWORK;
  if (status === 429) {
    const n = Math.max(1, Math.ceil(Number(err?.retryAfter) || 0));
    return err?.retryAfter ? `Too many tries. Try again in ${n} s.` : 'Too many tries. Wait a few minutes and try again.';
  }
  const method = String(req.method || 'GET').toUpperCase();
  const lower = text.toLowerCase();
  if (/^\/apps(\/|$)/.test(String(req.path || '')) && Object.hasOwn(APPS, text)) return APPS[text];
  for (const [m, p, s, sub, copy] of RULES) {
    if ((m === '*' || m === method) && s === status && pathMatches(p, req.path) && (!sub || lower.includes(sub.toLowerCase()))) {
      return fill(copy, { reason: text, ...vars });
    }
  }
  if (!text || isDecodeError(text)) {
    if (status >= 500) return 'VaporOS is busy or restarting. Try again in a moment.';
    return DECODE;
  }
  return capitalize(text);
}
