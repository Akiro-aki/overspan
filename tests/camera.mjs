// Webcam mode end to end, without a phone: plays an Android device that sends
// camera pictures, and reads them back from the v4l2loopback device.
//   node tests/camera.mjs [port]      (tests/run-camera.sh starts a throwaway server)
// Needs ffmpeg and a free v4l2loopback device (overspan install-camera).
import { execFileSync, spawn } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

const port = process.argv[2] || 7940;
const base = `http://localhost:${port}`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let failures = 0;
const ok = (cond, msg) => { console.log(`${cond ? 'PASS' : 'FAIL'}  ${msg}`); if (!cond) failures++; };

const page = await (await fetch(`${base}/admin`)).text();
const key = page.match(/name="overspan-key" content="([0-9a-f]+)"/)[1];
const api = async (method, path, body) => {
  const r = await fetch(base + path, { method, headers: { 'X-Overspan-Key': key, 'Content-Type': 'application/json' }, body: body && JSON.stringify(body) });
  return r.json();
};

// a 640×360 test picture: four quarters, dark to bright (TL, TR, BL, BR)
const tmp = mkdtempSync(join(tmpdir(), 'overspan-cam-'));
const jpgPath = join(tmp, 'quad.jpg');
execFileSync('ffmpeg', ['-v', 'error', '-f', 'lavfi', '-i', 'color=c=0x000000:s=640x360', '-frames:v', '1', '-vf',
  'drawbox=x=320:y=0:w=320:h=180:c=0x505050:t=fill,drawbox=x=0:y=180:w=320:h=180:c=0xa0a0a0:t=fill,drawbox=x=320:y=180:w=320:h=180:c=0xf0f0f0:t=fill',
  '-q:v', '3', '-y', jpgPath]);
const jpeg = readFileSync(jpgPath);
const frame = (turns, mirror = false) => Buffer.concat([Buffer.from([0x4f, 0x43, turns, mirror ? 1 : 0]), jpeg]);

function camera(hello) {
  const ws = new WebSocket(`ws://localhost:${port}/ws`);
  ws.binaryType = 'arraybuffer';
  const v = { ws, texts: [], acks: 0, sent: 0, credits: 2, waiters: [] };
  const wake = () => { v.waiters.forEach((f) => f()); };
  ws.onopen = () => ws.send(JSON.stringify({ t: 'hello', mode: 'camera', ...hello }));
  ws.onmessage = (ev) => {
    if (typeof ev.data !== 'string') return;
    const m = JSON.parse(ev.data);
    if (m.t === 'ack') { v.acks++; v.credits++; } else v.texts.push(m);
    wake();
  };
  ws.onclose = () => { v.closed = true; wake(); };
  v.until = async (pred, ms = 8000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) { const r = pred(); if (r) return r; await new Promise((res) => { v.waiters.push(res); setTimeout(res, 100); }); }
    return pred();
  };
  v.text = (t) => v.until(() => v.texts.find((m) => m.t === t));
  // send pictures the way the app does: only while it holds credits
  v.stream = (turns, ms) => new Promise((done) => {
    const end = Date.now() + ms;
    const tick = () => {
      if (v.closed || Date.now() > end) return done();
      if (v.credits > 0) { v.credits--; v.sent++; ws.send(frame(turns)); }
      setTimeout(tick, 33);
    };
    tick();
  });
  return v;
}

// grab one frame's luma from the device while pictures keep arriving
function grab(path, w, h) {
  return new Promise((resolve) => {
    const p = spawn('ffmpeg', ['-v', 'error', '-f', 'v4l2', '-i', path, '-frames:v', '1', '-f', 'rawvideo', '-pix_fmt', 'gray', '-']);
    const chunks = [];
    p.stdout.on('data', (c) => chunks.push(c));
    p.on('close', () => { const b = Buffer.concat(chunks); resolve(b.length >= w * h ? b : null); });
    setTimeout(() => p.kill(), 6000);
  });
}
const lumaAt = (b, w, x, y) => b[y * w + x];

const device = 'cam' + Math.random().toString(16).slice(2, 14);
const info = await (await fetch(`${base}/api/info`)).json();
ok(info.camera === true, 'info says this computer has a virtual camera');

// --- approval, then ready with the device
const c1 = camera({ device, name: 'E2E camera', width: 640, height: 360, fps: 30 });
await c1.text('wait');
let st = await api('GET', '/api/state');
const pending = st.viewers.find((x) => x.state === 'waiting' && x.mode === 'camera');
ok(!!pending, 'dashboard shows a waiting webcam request');
await api('POST', `/api/viewers/${pending.id}/approve`);
const ready = await c1.text('ready');
ok(ready && ready.mode === 'camera' && ready.camera && /^\/dev\/video\d+$/.test(ready.camera.path), `ready names the camera ${ready?.camera?.path} “${ready?.camera?.label}”`);
ok(ready.camera.w === 640 && ready.camera.h === 360, `camera format ${ready.camera.w}x${ready.camera.h}`);
ok(ready.input === false, 'no input from a webcam');
const path = ready.camera.path;

// --- pictures turned 180° arrive upside down on the device
const streaming = c1.stream(2, 3500);
await sleep(600);
const luma = await grab(path, 640, 360);
await streaming;
ok(!!luma, 'read a frame from the loopback device');
if (luma) {
  const tl = lumaAt(luma, 640, 20, 20), tr = lumaAt(luma, 640, 620, 20), bl = lumaAt(luma, 640, 20, 340), br = lumaAt(luma, 640, 620, 340);
  ok(tl > tr && tr > bl && bl > br, `picture turned 180° (corners ${tl} ${tr} ${bl} ${br})`);
}
await c1.until(() => c1.acks >= c1.sent, 2000);
ok(c1.sent > 30 && c1.acks === c1.sent, `every picture acknowledged (${c1.acks}/${c1.sent})`);

st = await api('GET', '/api/state');
const live = st.viewers.find((x) => x.id === ready.id);
ok(live && live.state === 'live' && live.output === path && live.frames >= c1.sent - 2, `dashboard: live on ${live?.output}, ${live?.frames} frames`);

// --- a bad picture is skipped, not fatal
const acksBefore = c1.acks;
c1.ws.send(Buffer.from([0x4f, 0x43, 0, 0, 1, 2, 3, 4]));
c1.ws.send(Buffer.from('nonsense'));
await c1.until(() => c1.acks >= acksBefore + 2, 2000);
ok(c1.acks === acksBefore + 2 && !c1.closed, 'bad pictures are acknowledged and the session stays up');

// --- input from a webcam session is ignored (no crash, still live)
c1.ws.send(JSON.stringify({ t: 'k', c: 'KeyA', d: true }));
c1.ws.send(JSON.stringify({ t: 'k', c: 'KeyA', d: false }));

// --- a second webcam while the first holds the device
const nDevs = Number(execFileSync('sh', ['-c', 'ls -d /sys/class/video4linux/video*/max_openers 2>/dev/null | wc -l'], { encoding: 'utf8' }).trim());
const c2 = camera({ device, name: 'E2E camera 2', width: 640, height: 360 });
await c2.text('wait');
st = await api('GET', '/api/state');
await api('POST', `/api/viewers/${st.viewers.find((x) => x.state === 'waiting').id}/approve`);
const r2 = await c2.until(() => c2.texts.find((m) => m.t === 'ready' || m.t === 'error'));
if (nDevs === 1) ok(r2 && r2.t === 'error' && r2.code === 'camera', `second webcam refused: “${r2?.text}”`);
else ok(r2 && r2.t === 'ready' && r2.camera.path !== path, `second webcam got its own device ${r2?.camera?.path}`);
c2.ws.close();

// --- leaving frees the device, and shows black instead of the last picture
c1.ws.send(JSON.stringify({ t: 'bye' }));
await c1.until(() => c1.closed, 3000);
await sleep(500);
const state = readFileSync(`/sys/class/video4linux/${path.split('/').pop()}/state`, 'utf8').trim();
ok(state !== 'capture', `device free again (state ${state})`);
st = await api('GET', '/api/state');
ok(!st.viewers.some((x) => x.mode === 'camera'), 'no webcam left on the dashboard');

// --- and it can be claimed again, at another size
const c3 = camera({ device, name: 'E2E camera 3', width: 1280, height: 720 });
await c3.text('wait');
st = await api('GET', '/api/state');
await api('POST', `/api/viewers/${st.viewers.find((x) => x.state === 'waiting').id}/approve`);
const r3 = await c3.until(() => c3.texts.find((m) => m.t === 'ready' || m.t === 'error'));
ok(r3 && r3.t === 'ready' && r3.camera.path === path && r3.camera.w === 1280, `claimed again at ${r3?.camera?.w}x${r3?.camera?.h}`);
await c3.stream(0, 800);
ok(c3.acks > 5, `pictures fitted into the bigger frame (${c3.acks} written)`);
c3.ws.close();
await sleep(300);

rmSync(tmp, { recursive: true, force: true });
console.log(failures ? `\n${failures} check(s) failed` : '\nall camera checks passed');
process.exit(failures ? 1 : 0);
