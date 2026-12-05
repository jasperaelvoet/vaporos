// Unit tests for static/js/messages.js: T5, pinned with the servers' words.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { DECODE, NETWORK, messageFor } from '../static/js/messages.js';

const err = (status, message, extra = {}) => ({ status, message, ...extra });

test('network, rate limit and decode errors', () => {
  assert.equal(messageFor(err(0, 'fetch failed'), { path: '/system' }), NETWORK);
  assert.equal(messageFor(err(429, 'too many', { retryAfter: 12 }), { method: 'POST', path: '/auth/login' }), 'Too many tries. Try again in 12 s.');
  assert.equal(messageFor(err(400, 'bad request body: invalid character'), { method: 'PUT', path: '/power' }), DECODE);
  assert.equal(messageFor(err(400, 'idle_minutes must be 1-1440'), { method: 'PUT', path: '/power' }), 'Idle_minutes must be 1-1440');
});

test('T5 rows', () => {
  const rows = [
    [503, 'Sunshine is still being set up; try again in a few seconds', 'GET', '/sunshine', 'Streaming is starting. Try again in a few seconds.'],
    [502, 'Sunshine is not answering: timeout', 'GET', '/sunshine/clients', "The stream server isn't answering. Restart streaming, or check the log."],
    [400, 'pairing failed: check the PIN and try again', 'POST', '/sunshine/pair', "That PIN didn't work. Check Moonlight and try again."],
    [409, 'no device is waiting to pair: start pairing in Moonlight, then enter the PIN it shows', 'POST', '/sunshine/pair', "Moonlight isn't waiting any more. Start pairing again in Moonlight."],
    [409, '2 devices are waiting to pair; choose which one this PIN is for', 'POST', '/sunshine/pair', 'More than one device is waiting. Choose the one that shows this PIN.'],
    [502, 'context deadline exceeded', 'POST', '/sunshine/pair', "Moonlight didn't finish pairing. Start again in Moonlight."],
    [404, 'no such client', 'DELETE', '/sunshine/clients/abc', 'Steam Deck was already unpaired.'],
    [500, 'settings saved, but Sunshine did not restart', 'PUT', '/sunshine/settings', "Saved, but streaming didn't restart. Restart it below."],
    [502, 'dial tcp: no such host', 'POST', '/update/check', "Couldn't reach the update server. Check the PC's internet connection."],
    [409, 'an update is already running', 'POST', '/update/stage', 'An update is already running.'],
    [409, 'version 2 is still being installed', 'POST', '/update/activate', 'Wait for the update to finish.'],
    [409, 'no update is staged', 'POST', '/update/activate', "There's no update waiting. Check again."],
    [409, 'version 2 failed to start before', 'POST', '/update/rollback', "Version 2 didn't start before, so VaporOS won't go back to it."],
    [400, '8192x8192@240: needs a 5000.0 MHz pixel clock (max 600 MHz)', 'POST', '/display/modes', 'Too much for the virtual screen: try a lower refresh rate.'],
    [400, '4096x2160@60: 4096x2160 is never offered', 'POST', '/display/modes', "4096 × 2160 can't be used; try 3840 × 2160."],
    [409, 'no supported GPU', 'PUT', '/display/settings', 'Needs a supported graphics card.'],
    [404, 'no such screen', 'PUT', '/display/screens/27eddd2e84ba', "VaporOS doesn't know this device's screen any more. Reload the page."],
    [400, 'kind must be auto, phone, handheld, tablet, laptop, monitor or tv', 'PUT', '/display/screens/27eddd2e84ba', 'Choose what it is from the list.'],
    [400, 'size must be between 0.4 and 2.5', 'PUT', '/display/screens/27eddd2e84ba', 'Use a size from 40% to 250%.'],
    [400, 'kind must be phone, handheld, tablet, laptop, monitor or tv', 'POST', '/sunshine/pair', 'Choose what it is from the list, or leave it on Automatic.'],
    [502, 'power-profiles-daemon is not answering', 'PUT', '/power', "Couldn't switch the power plan. Try again in a moment."],
    [502, 'power-profiles-daemon did not switch to the performance power plan', 'PUT', '/power', "Couldn't switch the power plan. Try again in a moment."],
    [409, 'this PC does not offer the performance power plan', 'PUT', '/power', "This PC doesn't offer that power plan."],
    [409, '/var/mnt/Games is in use; quit the game running from it and try again', 'DELETE', '/storage/libraries/u-1', 'Games is in use. Quit the game running from it, then try again.'],
    [400, '"localhost" is reserved', 'PUT', '/system/hostname', '"localhost" is reserved. Pick another name.'],
    [400, 'invalid hostname', 'PUT', '/system/hostname', 'Use 1–63 lowercase letters, digits or dashes, not starting or ending with a dash.'],
    [403, 'wrong password', 'POST', '/auth/password', "That's not the current password."],
    [403, 'the password is wrong', 'POST', '/extensions/coolercontrol', "That's not the VaporOS password."],
    [403, 'the password is wrong', 'PUT', '/extensions/coolercontrol/settings', "That's not the VaporOS password."],
    [403, 'Adding CoolerControl needs the admin password', 'POST', '/extensions/coolercontrol', 'Enter the VaporOS password.'],
    [403, 'Changing this setting needs the admin password', 'PUT', '/extensions/coolercontrol/settings', 'Enter the VaporOS password.'],
    [503, 'VaporOS is busy checking other sign-ins; try again in a moment', 'POST', '/extensions/coolercontrol', 'VaporOS is busy checking other passwords. Try again in a moment.'],
    [409, 'This version of VaporOS does not have TruckersMP.', 'POST', '/extensions/truckersmp', 'This version of VaporOS does not have TruckersMP.'],
    [401, 'wrong password', 'POST', '/auth/login', "That password isn't right."],
    [503, 'busy', 'POST', '/auth/login', 'VaporOS is busy checking other sign-ins. Try again in a moment.'],
    [403, 'wrong setup code', 'POST', '/auth/setup', "That setup code isn't right. Use the code on the screen connected to the PC."],
    [409, 'install running', 'POST', '/install/reboot', 'The install is still running.'],
  ];
  for (const [s, text, method, path, want] of rows) {
    assert.equal(messageFor(err(s, text), { method, path }, { v: '2', name: 'Steam Deck', label: 'Games' }), want, `${method} ${path} ${s}`);
  }
});

test('unknown errors show the server text, capitalised', () => {
  assert.equal(messageFor(err(409, 'disk is busy'), { method: 'POST', path: '/install' }), 'Disk is busy');
  assert.equal(messageFor(err(500, ''), { path: '/x' }), 'VaporOS is busy or restarting. Try again in a moment.');
});

test('Apps: refusal codes and statuses', () => {
  const rows = [
    [409, 'too-many', 'POST', '/apps', 'Two uploads are running already. Add this one once one of them is done.'],
    [409, 'adding', 'POST', '/apps/aq3x7kd2mwp/setup', 'A setup is being added to it already. Finish that one, or cancel it.'],
    [409, 'no-setup', 'DELETE', '/apps/aq3x7kd2mwp/setup', "That setup isn't being added any more."],
    [409, 'drive', 'POST', '/apps', "That drive can't take apps right now. Choose another one."],
    [507, 'no-space', 'PUT', '/apps/aq3x7kd2mwp/files/0?offset=0', 'The drive is out of space. Free up space, then try again.'],
    [409, 'not-streaming', 'POST', '/apps/aq3x7kd2mwp/start', 'Start a stream in Moonlight first, then press Start.'],
    [409, 'busy', 'DELETE', '/apps/aq3x7kd2mwp', 'VaporOS is still working on this app. Try again in a moment.'],
    [409, 'game-running', 'POST', '/apps/restart-steam', 'A game is running. Quit it first.'],
    [410, '', 'PUT', '/apps/aq3x7kd2mwp/files/2', 'This app was removed.'],
    [404, 'no such app', 'PUT', '/apps/aq3x7kd2mwp', "This app isn't in VaporOS any more."],
    [403, 'apps are added only from the local network', 'POST', '/apps', 'Apps can only be added from your home network.'],
    [403, 'apps are added only from the local network', 'PUT', '/apps/aq3x7kd2mwp/files/0?offset=0', 'Apps can only be added from your home network.'],
    [403, 'missing or invalid CSRF token', 'DELETE', '/apps/aq3x7kd2mwp', 'Missing or invalid CSRF token'],
    [400, 'target: "pfx/drive_c/windows/notepad.exe" is part of Wine', 'PUT', '/apps/aq3x7kd2mwp', "That's part of Wine, not the app. Choose the app's own .exe."],
    [400, 'arguments: an argument must be 1 to 256 bytes', 'PUT', '/apps/aq3x7kd2mwp', "VaporOS can't pass these arguments. Use at most 16 words, without % or control characters."],
    [400, 'target: pfx/drive_c/x.exe is no program it can start', 'PUT', '/apps/aq3x7kd2mwp', "VaporOS can't start that program. Use an .exe under pfx/drive_c/ or files/."],
    [503, 'apps.json unreadable', 'GET', '/apps', "VaporOS can't read its list of apps right now. Try again in a moment."],
    [400, 'name must be 1-60 characters', 'PUT', '/apps/aq3x7kd2mwp', 'Name must be 1-60 characters'],
  ];
  for (const [s, text, method, path, want] of rows) assert.equal(messageFor(err(s, text), { method, path }), want, `${method} ${path} ${s} ${text}`);
  assert.equal(messageFor(err(409, 'busy'), { method: 'POST', path: '/extensions/x' }), 'Busy', 'only under /apps');
});
