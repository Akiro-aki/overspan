// The tray icon end to end, through the real session bus and tray:
//   node tests/tray.mjs <port> <serverPid>     (tests/run-tray.sh starts the server)
// Reads the item and its menu with busctl, clicks menu entries, and plays
// devices asking to connect (webcam mode, so no monitors are created).
import { execFileSync } from 'node:child_process';

const port = process.argv[2];
const pid = process.argv[3];
const base = `http://localhost:${port}`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let failures = 0;
const ok = (cond, msg) => { console.log(`${cond ? 'PASS' : 'FAIL'}  ${msg}`); if (!cond) failures++; };

// '--' keeps arguments such as -1 from reading as options
const busctl = (cmd, ...a) => JSON.parse(execFileSync('busctl', ['--user', '--json=short', cmd, '--', ...a], { encoding: 'utf8' }) || 'null');
const page = await (await fetch(`${base}/admin`)).text();
const key = page.match(/name="overspan-key" content="([0-9a-f]+)"/)[1];
const state = async () => (await fetch(`${base}/api/state`, { headers: { 'X-Overspan-Key': key } })).json();

const until = async (pred, ms = 6000) => {
  const end = Date.now() + ms;
  while (Date.now() < end) { const r = await pred(); if (r) return r; await sleep(150); }
  return pred();
};

// --- registered with the tray
const name = `org.kde.StatusNotifierItem-${pid}-1`;
const owner = busctl('call', 'org.freedesktop.DBus', '/org/freedesktop/DBus', 'org.freedesktop.DBus', 'GetNameOwner', 's', name).data[0];
// watchers list an item by its well-known name or by its unique name
const listed = () => busctl('get-property', 'org.kde.StatusNotifierWatcher', '/StatusNotifierWatcher', 'org.kde.StatusNotifierWatcher', 'RegisteredStatusNotifierItems')
  .data.some((s) => s.startsWith(name) || s.startsWith(owner + '/'));
const registered = await until(listed);
ok(registered, `the tray lists the item (${name}, ${owner})`);

const props = () => busctl('call', name, '/StatusNotifierItem', 'org.freedesktop.DBus.Properties', 'GetAll', 's', 'org.kde.StatusNotifierItem').data[0];
let p = props();
ok(p.Id.data === 'overspan' && p.Status.data === 'Active' && p.Menu.data === '/MenuBar', `item: ${p.Id.data}, ${p.Status.data}, menu ${p.Menu.data}`);
ok(p.IconPixmap.data.length >= 4, `icon in ${p.IconPixmap.data.length} sizes`);
ok(p.ToolTip.data[2] === 'Overspan' && /Ready/.test(p.ToolTip.data[3]), `tooltip: ${JSON.stringify(p.ToolTip.data[3])}`);

// --- the menu
function menu() {
  const r = busctl('call', name, '/MenuBar', 'com.canonical.dbusmenu', 'GetLayout', 'iias', '0', '-1', '0');
  const flat = [];
  const walk = (node, depth) => {
    const [id, pr, kids] = node;
    const label = pr.label?.data?.replace(/__/g, '\u0000').replace(/_/g, '').replace(/\u0000/g, '_');
    if (id !== 0) flat.push({ id, depth, label, type: pr.type?.data, enabled: pr.enabled?.data !== false, checked: pr['toggle-state']?.data, toggle: pr['toggle-type']?.data });
    for (const k of kids) walk(k.data, depth + 1);
  };
  walk(r.data[1], 0);
  return { revision: r.data[0], items: flat };
}
const find = (m, label) => m.items.find((i) => i.label === label || (label instanceof RegExp && label.test(i.label || '')));
const click = (id) => busctl('call', name, '/MenuBar', 'com.canonical.dbusmenu', 'Event', 'isvu', String(id), 'clicked', 's', '', '0');

let m = menu();
ok(find(m, 'Ready for devices')?.enabled === false, 'menu: status line "Ready for devices"');
ok(!!find(m, /^On other devices: /), `menu: address line (${find(m, /^On other devices: /)?.label})`);
ok(find(m, 'Accept new devices')?.checked === 1, 'menu: "Accept new devices" is ticked');
ok(!!find(m, 'Open dashboard') && !!find(m, 'Quit Overspan'), 'menu: Open dashboard and Quit');

// --- a device asks: the icon asks for attention and the menu offers the answers
function device(n) {
  const ws = new WebSocket(`ws://localhost:${port}/ws`);
  const v = { texts: [], ws };
  ws.onopen = () => ws.send(JSON.stringify({ t: 'hello', mode: 'camera', device: 'tray' + n + Math.random().toString(16).slice(2, 10), name: `Tray_test ${n}`, width: 640, height: 360 }));
  ws.onmessage = (e) => { if (typeof e.data === 'string') v.texts.push(JSON.parse(e.data)); };
  ws.onclose = () => { v.closed = true; };
  return v;
}
const d1 = device(1);
ok(await until(() => props().Status.data === 'NeedsAttention'), 'a request turns the icon to NeedsAttention');
m = await until(() => { const x = menu(); return find(x, /^Tray_test 1 wants/) ? x : null; });
const ask = find(m ?? menu(), /^Tray_test 1 wants/);
ok(find(m ?? menu(), 'A device wants to connect')?.enabled === false, 'menu: status line says a device wants to connect');
ok(ask?.label === 'Tray_test 1 wants to connect to use its camera as a webcam', `menu: "${ask?.label}" (underscores kept)`);
p = props();
ok(/A device wants to connect/.test(p.ToolTip.data[3]), 'tooltip says a device wants to connect');
click(find(m, 'Decline').id);
ok(await until(() => d1.texts.find((t) => t.t === 'error' && t.code === 'denied')), 'Decline in the tray declines the device');
ok(await until(() => props().Status.data === 'Active' && !find(menu(), /^Tray_test 1 wants/)), 'the request leaves the menu');

// --- accept from the tray, then disconnect from the device's submenu
const d2 = device(2);
m = await until(() => { const x = menu(); return find(x, 'Accept once') ? x : null; });
click(find(m, 'Accept once').id);
const ready = await until(() => d2.texts.find((t) => t.t === 'ready' || t.t === 'error'));
ok(ready?.t === 'ready', `Accept once in the tray lets the device in (${ready?.t}${ready?.text ? ': ' + ready.text : ''})`);
m = await until(() => { const x = menu(); return find(x, 'Tray_test 2 · Webcam') ? x : null; });
const dev = m && find(m, 'Tray_test 2 · Webcam');
ok(!!dev, 'menu: the connected device has its own entry');
ok(/1 device connected/.test(props().ToolTip.data[3]), 'tooltip counts the device');
const st0 = await state();
ok((st0.settings.trusted || []).length === 0, 'Accept once does not remember the device');
const off = m && m.items.find((i) => i.label === 'Disconnect' && i.depth === dev.depth + 1);
ok(!!off, 'menu: Disconnect sits in the device submenu');
if (off) click(off.id);
ok(await until(() => d2.closed), 'Disconnect in the tray ends the session');

// --- the toggles change the server's settings
m = menu();
click(find(m, 'Accept new devices').id);
ok(await until(async () => (await state()).settings.enabled === false), 'unticking "Accept new devices" pauses the server');
ok(await until(() => find(menu(), 'Paused: not accepting devices')), 'menu says paused');
const d3 = device(3);
ok(await until(() => d3.texts.find((t) => t.code === 'disabled')), 'a device is refused while paused');
click(find(menu(), 'Accept new devices').id);
ok(await until(async () => (await state()).settings.enabled === true), 'ticking it again resumes');

// --- Quit
const quitId = find(menu(), 'Quit Overspan').id;
click(quitId);
const gone = await until(() => { try { process.kill(Number(pid), 0); return false; } catch { return true; } }, 8000);
ok(gone, 'Quit in the tray stops Overspan');
ok(await until(() => !listed()), 'and its icon leaves the tray');

console.log(failures ? `\n${failures} check(s) failed` : '\nall tray checks passed');
process.exit(failures ? 1 : 0);
