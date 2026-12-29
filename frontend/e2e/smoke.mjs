#!/usr/bin/env node
// Real headless-browser end-to-end smoke suite for Vibarr.
// Builds a temporary Vibarr binary, seeds 1,100 movies into SQLite, drives real Chromium/Chrome
// over CDP (zero extra npm dependencies), and verifies:
//   1. First-run owner setup, sign-out, and password sign-in with zero console/page errors
//   2. Large-library pagination (500 -> Load More -> 1,000 -> 1,100) + server-backed search & year search
//   3. General settings persistence across full page reload
//   4. Streaming backup export-link, archive verification, and live restore round-trip
//   5. Multi-root Continue Watching identity and main-root deletion isolation
//   6. Downloads app: side menu, History filters/search/Play, Messages panels, and the way back to Vibarr

import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, '../..');

function findChrome() {
  const candidates = [
    process.env.CHROME_PATH,
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/Applications/Chromium.app/Contents/MacOS/Chromium',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/google-chrome',
  ].filter(Boolean);
  for (const p of candidates) {
    if (fs.existsSync(p)) return p;
  }
  return '';
}

async function freePort() {
  return await new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      srv.close(() => resolve(addr.port));
    });
    srv.on('error', reject);
  });
}

async function waitForHTTP(url, timeoutMs = 20000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    try {
      const r = await fetch(url);
      if (r.ok) return r;
    } catch {}
    await new Promise((r) => setTimeout(r, 150));
  }
  throw new Error(`Timed out waiting for ${url}`);
}

class CDPClient {
  constructor(wsUrl) {
    this.wsUrl = wsUrl;
    this.seq = 0;
    this.pending = new Map();
    this.consoleErrors = [];
    this.pageErrors = [];
  }
  async connect() {
    this.ws = new WebSocket(this.wsUrl);
    await new Promise((resolve, reject) => {
      this.ws.addEventListener('open', resolve, { once: true });
      this.ws.addEventListener('error', reject, { once: true });
    });
    this.ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(String(ev.data));
      if (msg.id && this.pending.has(msg.id)) {
        const { resolve, reject } = this.pending.get(msg.id);
        this.pending.delete(msg.id);
        if (msg.error) reject(new Error(msg.error.message || JSON.stringify(msg.error)));
        else resolve(msg.result);
      } else if (msg.method === 'Runtime.exceptionThrown') {
        this.pageErrors.push(msg.params?.exceptionDetails?.text || 'uncaught exception');
      } else if (msg.method === 'Console.messageAdded' && msg.params?.message?.level === 'error') {
        this.consoleErrors.push(msg.params.message.text || 'console error');
      }
    });
    await this.send('Page.enable');
    await this.send('Runtime.enable');
    await this.send('Console.enable');
  }
  send(method, params = {}) {
    const id = ++this.seq;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }
  async evalJS(expression) {
    const res = await this.send('Runtime.evaluate', {
      expression,
      awaitPromise: true,
      returnByValue: true,
    });
    if (res.exceptionDetails) {
      throw new Error(res.exceptionDetails.exception?.description || res.exceptionDetails.text || 'eval failed');
    }
    return res.result?.value;
  }
  async waitUntil(predicateExpr, label, timeoutMs = 15000) {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      const val = await this.evalJS(predicateExpr);
      if (val) return val;
      await new Promise((r) => setTimeout(r, 150));
    }
    throw new Error(`Timed out waiting for: ${label}`);
  }
  close() {
    try { this.ws?.close(); } catch {}
  }
}

// A 32x32 black H.264 clip with four frames spread over 90 minutes. The player refuses to start a file
// it cannot read as video, so the seeded library files have to be real ones.
const tinyMP4 = Buffer.from([
  'AAAAIGZ0eXBpc29tAAACAGlzb21pc28yYXZjMW1wNDEAAALtbW9vdgAAAGxtdmhkAAAAAAAAAAAAAAAAAAAD6ABSaagAAQAAAQAAAAAAAAAAAAAAAAEAAAAA',
  'AAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAgAAAjx0cmFrAAAAXHRraGQAAAADAAAAAAAAAAAAAAAB',
  'AAAAAABSaagAAAAAAAAAAAAAAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAABAAAAAAAAAAAAAAAAAABAAAAAACAAAAAgAAAAAAAkZWR0cwAAABxlbHN0AAAAAAAA',
  'AAEAUmmoAAAAAAABAAAAAAG0bWRpYQAAACBtZGhkAAAAAAAAAAAAAAAAAABAAAVGQABVxAAAAAAALWhkbHIAAAAAAAAAAHZpZGUAAAAAAAAAAAAAAABWaWRl',
  'b0hhbmRsZXIAAAABX21pbmYAAAAUdm1oZAAAAAEAAAAAAAAAAAAAACRkaW5mAAAAHGRyZWYAAAAAAAAAAQAAAAx1cmwgAAAAAQAAAR9zdGJsAAAAo3N0c2QA',
  'AAAAAAAAAQAAAJNhdmMxAAAAAAAAAAEAAAAAAAAAAAAAAAAAAAAAACAAIABIAAAASAAAAAAAAAABDExhdmMgbGlieDI2NAAAAAAAAAAAAAAAAAAAAAAAAAAA',
  'GP//AAAALWF2Y0MBQsAK/+EAFWdCwArclsBEAAADAAQAAAMACDxIngEABWjODyyAAAAAEHBhc3AAAAABAAAAAQAAACBzdHRzAAAAAAAAAAIAAAADAcIAAAAA',
  'AAEAAEAAAAAAHHN0c2MAAAAAAAAAAQAAAAEAAAAEAAAAAQAAACRzdHN6AAAAAAAAAAAAAAAEAAAAEQAAABQAAAAUAAAAFAAAABRzdGNvAAAAAAAAAAEAAAMd',
  'AAAAPXVkdGEAAAA1bWV0YQAAAAAAAAAhaGRscgAAAAAAAAAAbWRpcmFwcGwAAAAAAAAAAAAAAAAIaWxzdAAAAAhmcmVlAAAAVW1kYXQAAAANZYiEBLyYoAA4',
  'oyddeAAAABBliIIBf///w9FAAFXnyddeAAAAEGWIhAX///8PRQABV58nXXgAAAAQZYiCAX///8PRQABV58nXXg==',
].join(''), 'base64');

// The clip plus a trailing MP4 'free' box holding a marker, so copies in different folders differ in their bytes.
function markedMP4(marker) {
  const head = Buffer.alloc(8);
  head.writeUInt32BE(8 + marker.length, 0);
  head.write('free', 4, 'latin1');
  return Buffer.concat([tinyMP4, head, Buffer.from(marker, 'latin1')]);
}

async function main() {
  const chromeBin = findChrome();
  if (!chromeBin) {
    const requireBrowser = process.env.CI === 'true' || process.env.E2E_REQUIRE_BROWSER === '1';
    if (requireBrowser) {
      throw new Error('No headless Chrome/Chromium binary found while CI/E2E_REQUIRE_BROWSER is enabled');
    }
    console.log('SKIP: no headless Chrome/Chromium binary found (set CHROME_PATH to run browser E2E)');
    process.exit(0);
  }

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'vibarr-e2e-'));
  const configDir = path.join(tmpDir, 'config');
  const dataDir = path.join(tmpDir, 'data');
  const mainMediaDir = path.join(tmpDir, 'media-main');
  const nasMediaDir = path.join(tmpDir, 'media-nas');
  const binPath = path.join(tmpDir, 'vibarr');
  fs.mkdirSync(configDir, { recursive: true });
  fs.mkdirSync(dataDir, { recursive: true });
  fs.mkdirSync(path.join(mainMediaDir, 'Movies', 'Echo (2021)'), { recursive: true });
  fs.mkdirSync(path.join(nasMediaDir, 'Movies', 'Echo (2021)'), { recursive: true });
  fs.writeFileSync(path.join(mainMediaDir, 'Movies', 'Echo (2021)', 'Echo (2021).mp4'), markedMP4('MAIN-VIDEO'));
  fs.writeFileSync(path.join(nasMediaDir, 'Movies', 'Echo (2021)', 'Echo (2021).mp4'), markedMP4('NAS-VIDEO'));

  let serverProc = null;
  let chromeProc = null;
  let cdp = null;

  try {
    console.log('[e2e] Building embedded UI + temporary Vibarr binary...');
    execFileSync('npm', ['run', 'build'], { cwd: path.join(repoRoot, 'frontend'), stdio: 'pipe' });
    execFileSync('go', ['build', '-o', binPath, './cmd/vibarr'], { cwd: repoRoot, stdio: 'pipe' });

    const port = await freePort();
    const cdpPort = await freePort();
    const baseURL = `http://127.0.0.1:${port}`;

    serverProc = spawn(binPath, [], {
      cwd: tmpDir,
      env: {
        ...process.env,
        VIBARR_HOST: '127.0.0.1',
        VIBARR_SETUP_TOKEN: 'e2e-smoke-setup-token',
        VIBARR_PORT: String(port),
        VIBARR_CONFIG_DIR: configDir,
        VIBARR_DATA_DIR: dataDir,
      },
      stdio: 'pipe',
    });

    await waitForHTTP(`${baseURL}/api/v1/health`);
    console.log(`[e2e] Vibarr listening on ${baseURL}`);

    // Seed 1,100 movies directly into vibarr.db using sqlite3 or Go? Use sqlite3 CLI!
    const dbPath = path.join(configDir, 'vibarr.db');
    const sqlLines = ['BEGIN;'];
    for (let i = 1; i <= 1100; i++) {
      const year = i === 1 ? 1977 : 2000 + (i % 25);
      const title = i === 1 ? 'Oldest Archive Film' : `Smoke Test Movie ${String(i).padStart(4, '0')}`;
      sqlLines.push(
        `INSERT INTO titles (tmdb_id, media_type, title, year, monitored, created_at, updated_at) VALUES (${100000 + i}, 'movie', '${title}', ${year}, 1, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`,
      );
    }
    sqlLines.push('COMMIT;');
    execFileSync('sqlite3', [dbPath], { input: sqlLines.join('\n'), stdio: ['pipe', 'pipe', 'pipe'] });
    console.log('[e2e] Seeded 1,100 movies into temporary SQLite database');

    const chromeProfile = path.join(tmpDir, 'chrome-profile');
    chromeProc = spawn(chromeBin, [
      '--headless=new',
      `--remote-debugging-port=${cdpPort}`,
      `--user-data-dir=${chromeProfile}`,
      '--no-first-run',
      '--no-default-browser-check',
      '--disable-gpu',
      '--use-mock-keychain',
      '--password-store=basic',
      '--window-size=1440,900',
      'about:blank',
    ], { stdio: 'pipe' });

    const targetsRes = await waitForHTTP(`http://127.0.0.1:${cdpPort}/json/list`);
    const targets = await targetsRes.json();
    const pageTarget = targets.find((x) => x.type === 'page') || targets[0];
    if (!pageTarget?.webSocketDebuggerUrl) throw new Error('No CDP page target found');

    cdp = new CDPClient(pageTarget.webSocketDebuggerUrl);
    await cdp.connect();

    // 1. Navigate & complete first-run owner setup via real browser session.
    await cdp.send('Page.navigate', { url: baseURL });
    await cdp.waitUntil(`document.body && document.body.innerText.length > 20`, 'app render');

    const setupOk = await cdp.evalJS(`(async () => {
      const r = await fetch('/api/v1/auth/setup', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username: 'e2eowner', password: 'E2EOwnerPassword123!', setup_token: 'e2e-smoke-setup-token' }),
      });
      return r.ok;
    })()`);
    if (!setupOk) throw new Error('First-run setup failed');

    // Sign out & sign back in through the real login endpoint in the browser context.
    const reloginOk = await cdp.evalJS(`(async () => {
      await fetch('/api/v1/auth/logout', { method: 'POST' });
      const r = await fetch('/api/v1/auth/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username: 'e2eowner', password: 'E2EOwnerPassword123!' }),
      });
      return r.ok;
    })()`);
    if (!reloginOk) throw new Error('Browser sign-in failed');

    // Dismiss first-run workspace wizard by saving initial download_mode, then reload into Library view.
    await cdp.evalJS(`(async () => {
      await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ download_mode: 'usenet', stack_mode: 'vibarr' }),
      });
      location.hash = '#media-collection';
    })()`);
    await cdp.send('Page.reload', { ignoreCache: true });
    await cdp.waitUntil(`document.body && document.body.innerText.includes('500') && document.body.innerText.includes('1100')`, 'initial 500/1100 movie pagination indicator');

    // Advance local render cap through real UI buttons until server 'Load More' appears, then page 500 -> 1,000 -> 1,100!
    for (let step = 0; step < 12; step++) {
      const done = await cdp.evalJS(`(() => {
        if (document.body.innerText.includes('Oldest Archive Film')) return 'found';
        const btns = [...document.querySelectorAll('button')];
        const loadMore = btns.find((b) => /^load more$/i.test((b.textContent || '').trim()));
        if (loadMore) { loadMore.click(); return 'clicked_server'; }
        const showAll = btns.find((b) => /^show all$/i.test((b.textContent || '').trim()));
        if (showAll) { showAll.click(); return 'clicked_show_all'; }
        const load60 = btns.find((b) => /load 60 more/i.test(b.textContent || ''));
        if (load60) { load60.click(); return 'clicked_60'; }
        return 'wait';
      })()`);
      if (done === 'found') break;
      await new Promise((r) => setTimeout(r, 350));
    }
    await cdp.waitUntil(`document.body.innerText.includes('Oldest Archive Film')`, 'final page containing oldest movie');

    // Verify server-backed year search ('1977') finds Oldest Archive Film!
    const yearSearchCount = await cdp.evalJS(`(async () => {
      const r = await fetch('/api/v1/movies?compact=1&limit=50&q=1977');
      const d = await r.json();
      const items = Array.isArray(d) ? d : (d.items || []);
      return items.filter((m) => m.title === 'Oldest Archive Film').length;
    })()`);
    if (yearSearchCount !== 1) throw new Error(`Expected year search '1977' to find Oldest Archive Film, got ${yearSearchCount}`);
    console.log('[e2e] PASS: Login, 1,100-movie pagination (500->1000->1100), and year search verified');

    // 3. Settings persistence across full page reload.
    const savedName = await cdp.evalJS(`(async () => {
      const p = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ instance_name: 'Vibarr E2E Verified', player_auto_fullscreen: false }),
      });
      if (!p.ok) return '';
      return 'ok';
    })()`);
    if (savedName !== 'ok') throw new Error('Settings PATCH failed');

    await cdp.send('Page.reload', { ignoreCache: true });
    await cdp.waitUntil(`document.body && document.body.innerText.length > 20`, 'reload after settings save');
    const persisted = await cdp.evalJS(`(async () => {
      const r = await fetch('/api/v1/settings');
      return await r.json();
    })()`);
    if (persisted.instance_name !== 'Vibarr E2E Verified' || persisted.player_auto_fullscreen !== false) {
      throw new Error(`Settings did not persist across reload: ${JSON.stringify(persisted)}`);
    }
    console.log('[e2e] PASS: Settings persisted cleanly across page reload');

    // 4. Streaming backup export link -> mutate live state -> verify archive -> live restore round-trip!
    const backupSummary = await cdp.evalJS(`(async () => {
      const pass = 'StrongBackupPassphrase123!';
      const r = await fetch('/api/v1/system/backups/export-link', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ passphrase: pass, passphrase_confirm: pass }),
      });
      if (!r.ok) throw new Error('export-link failed: ' + r.status);
      const d = await r.json();
      const dl = await fetch(d.download_url);
      if (!dl.ok) throw new Error('download failed: ' + dl.status);
      const blob = await dl.blob();
      if (!(blob.size > 100)) throw new Error('archive too small: ' + blob.size);

      // Verify exported archive via multipart /verify.
      const vfd = new FormData();
      vfd.append('file', blob, d.filename || 'e2e.vbrbak');
      vfd.append('passphrase', pass);
      const vr = await fetch('/api/v1/system/backups/verify', { method: 'POST', body: vfd });
      if (!vr.ok) throw new Error('verify failed: ' + vr.status + ' ' + await vr.text());
      const vdata = await vr.json();

      // Mutate live state before restoring so restore genuinely reverts live DB state.
      const mut = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ instance_name: 'Mutated Before Restore' }),
      });
      if (!mut.ok) throw new Error('pre-restore mutate failed: ' + mut.status);

      // Open an explicit live SSE stream and wait until readyState === OPEN so the regression proves
      // an active browser EventSource is open at the exact instant live restore begins (no deadlock).
      const es = new EventSource('/api/v1/events');
      let sseOpened = false;
      let sseClosedDuringRestore = false;
      await new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error('SSE did not open before restore')), 8000);
        es.onopen = () => { sseOpened = true; clearTimeout(timer); resolve(); };
        es.onerror = () => {
          if (!sseOpened) {
            clearTimeout(timer);
            reject(new Error('SSE errored before opening'));
          }
        };
      });
      let resolveSSEClosed;
      const sseClosedPromise = new Promise((resolve) => { resolveSSEClosed = resolve; });
      es.onerror = () => {
        sseClosedDuringRestore = true;
        resolveSSEClosed?.();
      };

      // Perform live restore via multipart /restore while SSE is connected.
      const rfd = new FormData();
      rfd.append('file', blob, d.filename || 'e2e.vbrbak');
      rfd.append('passphrase', pass);
      rfd.append('confirm', 'RESTORE');
      const rr = await fetch('/api/v1/system/backups/restore', { method: 'POST', body: rfd });
      // Wait briefly for browser to deliver the disconnect event before closing the client handle.
      await Promise.race([sseClosedPromise, new Promise((r) => setTimeout(r, 1500))]);
      es.close();
      if (!rr.ok) throw new Error('restore failed: ' + rr.status + ' ' + await rr.text());
      const rdata = await rr.json();
      if (!rdata.restored || !rdata.relogin_required) {
        throw new Error('unexpected restore response: ' + JSON.stringify(rdata));
      }

      // Sign back in after session revocation, verify a fresh EventSource reconnects cleanly,
      // and confirm pre-mutation state was restored.
      const lr = await fetch('/api/v1/auth/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username: 'e2eowner', password: 'E2EOwnerPassword123!' }),
      });
      if (!lr.ok) throw new Error('post-restore login failed: ' + lr.status);
      let sseReconnected = false;
      const es2 = new EventSource('/api/v1/events');
      await new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error('SSE did not reconnect after restore')), 8000);
        es2.onopen = () => { sseReconnected = true; clearTimeout(timer); resolve(); };
        es2.onerror = () => {
          if (!sseReconnected) {
            clearTimeout(timer);
            reject(new Error('post-restore SSE errored before opening'));
          }
        };
      });
      es2.close();
      const sr = await fetch('/api/v1/settings');
      const sdata = await sr.json();
      return {
        bytes: blob.size,
        sseOpened,
        sseClosedDuringRestore,
        sseReconnected,
        verifiedAppVersion: vdata.manifest?.app_version || '',
        restoredInstanceName: sdata.instance_name || '',
      };
    })()`);
    if (
      backupSummary.restoredInstanceName !== 'Vibarr E2E Verified' ||
      !backupSummary.sseOpened ||
      !backupSummary.sseClosedDuringRestore ||
      !backupSummary.sseReconnected
    ) {
      throw new Error(`Backup restore SSE/state check failed: ${JSON.stringify(backupSummary)}`);
    }
    console.log(`[e2e] PASS: Backup export (${backupSummary.bytes}B), verify (v${backupSummary.verifiedAppVersion}), and live restore with open SSE (closed=true, reconnected=true) verified`);

    // 5. Multi-root Continue Watching identity and main-root deletion isolation.
    const multiRootCheck = await cdp.evalJS(`(async () => {
      const mainPath = ${JSON.stringify(mainMediaDir)};
      const nasPath = ${JSON.stringify(nasMediaDir)};
      const rel = 'Movies/Echo (2021)/Echo (2021).mp4';

      const p1 = await fetch('/api/v1/settings', {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ media_dir: mainPath, module_web_player: true }),
      });
      if (!p1.ok) throw new Error('set media_dir failed: ' + p1.status + ' ' + await p1.text());

      const rAdd = await fetch('/api/v1/library/roots', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ path: nasPath, label: 'NAS', media_kind: 'any' }),
      });
      if (!rAdd.ok) throw new Error('add NAS root failed: ' + rAdd.status + ' ' + await rAdd.text());
      const nasRoot = await rAdd.json();

      const rList = await (await fetch('/api/v1/library/roots')).json();
      const mainRoot = (rList.roots || []).find((x) => x.is_main);
      if (!mainRoot?.id || !nasRoot?.id) throw new Error('missing main or NAS root id');

      // Save distinct progress for both roots on the identical relative path.
      for (const entry of [
        { root_id: mainRoot.id, position_s: 420 },
        { root_id: nasRoot.id, position_s: 1260 },
      ]) {
        const pr = await fetch('/api/v1/player/progress', {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ path: rel, root_id: entry.root_id, position_s: entry.position_s, duration_s: 7200 }),
        });
        if (!pr.ok) throw new Error('save progress failed: ' + pr.status + ' ' + await pr.text());
      }

      const cw1 = await (await fetch('/api/v1/player/continue-watching')).json();
      const items1 = cw1.items || [];
      const mainItem = items1.find((x) => x.rel_path === rel && x.root_id === mainRoot.id);
      const nasItem = items1.find((x) => x.rel_path === rel && x.root_id === nasRoot.id);
      if (!mainItem || !nasItem || mainItem.position_s !== 420 || nasItem.position_s !== 1260) {
        throw new Error('Continue Watching missing concrete root_ids: ' + JSON.stringify(items1));
      }

      // Delete ONLY the main-root Continue Watching entry using its concrete root_id.
      const dr = await fetch('/api/v1/player/progress?path=' + encodeURIComponent(rel) + '&root_id=' + encodeURIComponent(mainItem.root_id), {
        method: 'DELETE',
      });
      if (!dr.ok) throw new Error('delete main progress failed: ' + dr.status + ' ' + await dr.text());

      const cw2 = await (await fetch('/api/v1/player/continue-watching')).json();
      const items2 = cw2.items || [];
      return {
        afterCount: items2.length,
        remainingRoot: items2[0]?.root_id || '',
        expectedMainRoot: mainRoot.id,
        expectedNasRoot: nasRoot.id,
        remainingPos: items2[0]?.position_s || 0,
      };
    })()`);
    if (
      multiRootCheck.afterCount !== 1 ||
      multiRootCheck.remainingRoot !== multiRootCheck.expectedNasRoot ||
      multiRootCheck.remainingPos !== 1260
    ) {
      throw new Error(`Multi-root Continue Watching isolation failed: ${JSON.stringify(multiRootCheck)}`);
    }
    console.log('[e2e] PASS: Multi-root Continue Watching identity and main-root deletion isolation verified');

    // Seed two imported History rows targeting the identical rel_path on Main vs NAS roots PLUS one
    // unresolved historical row (final_root_id = '') so we can assert:
    //  1) Real History search row filtering
    //  2) Unresolved row renders .ht-unresolved and NEVER exposes ambiguous automatic Play
    //  3) Clicking Play on both resolved duplicate-root History rows loads their distinct bytes!
    const histSQL = [
      'BEGIN;',
      `INSERT INTO downloads (release_title, protocol, state, final_path, final_root_id, created_at, updated_at) VALUES ('Echo.Main.Root.2026', 'usenet', 'imported', 'Movies/Echo (2021)/Echo (2021).mp4', '${multiRootCheck.expectedMainRoot}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`,
      `INSERT INTO downloads (release_title, protocol, state, final_path, final_root_id, created_at, updated_at) VALUES ('Echo.NAS.Root.2026', 'usenet', 'imported', 'Movies/Echo (2021)/Echo (2021).mp4', '${multiRootCheck.expectedNasRoot}', '2026-01-01T00:01:00Z', '2026-01-01T00:01:00Z');`,
      `INSERT INTO downloads (release_title, protocol, state, final_path, final_root_id, created_at, updated_at) VALUES ('Echo.Unresolved.Root.2026', 'usenet', 'imported', 'Movies/Echo (2021)/Echo (2021).mp4', '', '2026-01-01T00:02:00Z', '2026-01-01T00:02:00Z');`,
      'COMMIT;',
    ].join('\n');
    execFileSync('sqlite3', [dbPath], { input: histSQL, stdio: ['pipe', 'pipe', 'pipe'] });

    // 6. Downloads app in the shared app shell: side menu selection, History filters/search outcome, duplicate-root History Play, Messages panels, and <- Vibarr return.
    // Other apps use the same shell, so the Downloads one is recognized by its name plus its own toolbar.
    const downloadsShell = `(document.querySelector('.as-shell .as-brand-name')?.textContent || '').trim() === 'Downloads' && !!document.querySelector('.as-bar .dl-bar-right')`;
    const openDownloadsSection = async (label) => {
      await cdp.evalJS(`(() => {
        const item = Array.from(document.querySelectorAll('.as-menu .as-item:not(.as-child)'))
          .find((b) => (b.querySelector('.as-lbl')?.textContent || '').trim() === ${JSON.stringify(label)});
        if (!item) throw new Error('Downloads menu entry not found: ' + ${JSON.stringify(label)});
        item.click();
      })()`);
      await cdp.waitUntil(
        `(() => {
          const current = Array.from(document.querySelectorAll('.as-menu .as-item[aria-current="page"] .as-lbl')).map((el) => (el.textContent || '').trim());
          return current.length === 1 && current[0] === ${JSON.stringify(label)}
            && (document.querySelector('.as-bar .as-title')?.textContent || '').trim() === ${JSON.stringify(label)};
        })()`,
        `${label} selected in the Downloads menu and named in the header`
      );
    };
    await cdp.evalJS(`window.location.hash = '#media-queue'`);
    await cdp.send('Page.reload', { ignoreCache: true });
    await cdp.waitUntil(`${downloadsShell} && !!document.querySelector('.as-menu .as-back')`, 'Downloads app menu and header');
    const dlMenu = await cdp.evalJS(`Array.from(document.querySelectorAll('.as-menu .as-item:not(.as-child) .as-lbl')).map((el) => (el.textContent || '').trim())`);
    const missingEntries = ['Queue', 'History', 'Messages', 'Settings'].filter((label) => !dlMenu.includes(label));
    if (missingEntries.length > 0) {
      throw new Error(`Downloads menu is missing ${missingEntries.join(', ')} for owner, got ${JSON.stringify(dlMenu)}`);
    }
    // Open History and require it to be the current menu entry, plus strict filter pill transitions & search result filtering.
    await openDownloadsSection('History');
    await cdp.waitUntil(
      `!!document.querySelector('#dl-history-search') && document.querySelectorAll('.ht-title').length >= 2`,
      'History section open with seeded duplicate-root rows'
    );
    await cdp.evalJS(`(async () => {
      const titles = () => Array.from(document.querySelectorAll('.ht-title')).map((el) => (el.textContent || '').trim());
      const initTitles = titles();
      if (!initTitles.includes('Echo.Main.Root.2026') || !initTitles.includes('Echo.NAS.Root.2026')) {
        throw new Error('Expected both duplicate-root History rows initially, got: ' + JSON.stringify(initTitles));
      }
      const pills = Array.from(document.querySelectorAll('.dl-subbar .dl-subpill'));
      for (const label of ['Success', 'Failed', 'In Progress', 'All']) {
        const p = pills.find((b) => new RegExp('^' + label, 'i').test((b.textContent || '').trim()));
        if (!p) throw new Error('Missing required History filter pill: ' + label);
        p.click();
        await new Promise((r) => setTimeout(r, 30));
        if (!p.classList.contains('active')) throw new Error('History filter pill did not activate: ' + label);
      }
      const inp = document.querySelector('#dl-history-search');
      if (!inp) throw new Error('History search input missing');
      // Filter to NAS row and verify matching row stays while Main row disappears.
      inp.value = 'Echo.NAS.Root';
      inp.dispatchEvent(new Event('input', { bubbles: true }));
      await new Promise((r) => setTimeout(r, 60));
      const filteredTitles = titles();
      if (filteredTitles.length !== 1 || filteredTitles[0] !== 'Echo.NAS.Root.2026') {
        throw new Error('History search did not filter rows accurately: ' + JSON.stringify(filteredTitles));
      }
      const clrBtn = document.querySelector('.dl-subsearch-clr');
      if (!clrBtn) throw new Error('History search clear button did not appear after typing query');
      clrBtn.click();
      await new Promise((r) => setTimeout(r, 60));
      const restoredTitles = titles();
      if (inp.value !== '' || !restoredTitles.includes('Echo.Main.Root.2026') || !restoredTitles.includes('Echo.NAS.Root.2026') || !restoredTitles.includes('Echo.Unresolved.Root.2026')) {
        throw new Error('History search clear button did not restore rows: ' + JSON.stringify(restoredTitles));
      }
      // Verify the unresolved historical download displays .ht-unresolved and does NOT expose Play.
      const rows = Array.from(document.querySelectorAll('.ht-row'));
      const unresRow = rows.find((r) => (r.querySelector('.ht-title')?.textContent || '').trim() === 'Echo.Unresolved.Root.2026');
      if (!unresRow) throw new Error('Unresolved History row missing');
      if (!unresRow.querySelector('.ht-unresolved')) throw new Error('Unresolved History row missing .ht-unresolved badge');
      if (unresRow.querySelector('.ht-btn.primary')) throw new Error('Unresolved History row must not expose ambiguous automatic Play button');
    })()`);

    // Click Play on BOTH duplicate-root History rows through the real UI and verify each loads its
    // root-specific media stream payload (MAIN-VIDEO vs NAS-VIDEO)!
    for (const tc of [
      { releaseTitle: 'Echo.NAS.Root.2026', wantRoot: multiRootCheck.expectedNasRoot, marker: 'NAS-VIDEO' },
      { releaseTitle: 'Echo.Main.Root.2026', wantRoot: multiRootCheck.expectedMainRoot, marker: 'MAIN-VIDEO' },
    ]) {
      await cdp.evalJS(`(() => {
        const rows = Array.from(document.querySelectorAll('.ht-row'));
        const row = rows.find((r) => (r.querySelector('.ht-title')?.textContent || '').trim() === ${JSON.stringify(tc.releaseTitle)});
        if (!row) throw new Error('History row not found for play: ' + ${JSON.stringify(tc.releaseTitle)});
        const btn = row.querySelector('.ht-btn.primary');
        if (!btn) throw new Error('Play button missing on History row: ' + ${JSON.stringify(tc.releaseTitle)});
        btn.click();
      })()`);
      await cdp.waitUntil(`!!document.querySelector('video') && !!(document.querySelector('video').currentSrc || document.querySelector('video').getAttribute('src'))`, `Player video mounted for ${tc.releaseTitle}`);
      const playRes = await cdp.evalJS(`(async () => {
        const v = document.querySelector('video');
        const src = v.getAttribute('src') || v.currentSrc || '';
        const resp = await fetch(src);
        const bytes = new Uint8Array(await resp.arrayBuffer());
        return { src, status: resp.status, body: btoa(String.fromCharCode(...bytes)) };
      })()`);
      if (playRes.status !== 200 || !playRes.src.includes(tc.wantRoot) || playRes.body !== markedMP4(tc.marker).toString('base64')) {
        throw new Error(`Duplicate-root UI History Play failed for ${tc.releaseTitle}: ${JSON.stringify(playRes)} wantRoot=${tc.wantRoot} wantMarker=${tc.marker}`);
      }
      // Return to Downloads -> History for the next item / Messages verification.
      await cdp.evalJS(`window.location.hash = '#media-queue'`);
      await cdp.waitUntil(downloadsShell, 'return to the Downloads app');
      await openDownloadsSection('History');
      await cdp.waitUntil(`document.querySelectorAll('.ht-title').length >= 2`, 're-open History section');
    }
    // Open Messages and verify BOTH Blocklist (.bl-wrap) and Event Log (.el-wrap) views explicitly.
    await openDownloadsSection('Messages');
    await cdp.waitUntil(`!!document.querySelector('.bl-wrap')`, 'Messages Blocklist panel');
    await cdp.evalJS(`(() => {
      const pills = Array.from(document.querySelectorAll('.dl-subbar .dl-subpill'));
      const ev = pills.find((b) => /Event Log/i.test(b.textContent || ''));
      if (!ev) throw new Error('Missing Event Log sub-tab in Messages');
      ev.click();
    })()`);
    await cdp.waitUntil(`!!document.querySelector('.el-wrap') && !!document.querySelector('#dl-events-search')`, 'Messages Event Log panel');
    await cdp.evalJS(`(() => {
      const pills = Array.from(document.querySelectorAll('.dl-subbar .dl-subpill'));
      const bl = pills.find((b) => /Blocklist/i.test(b.textContent || ''));
      if (!bl) throw new Error('Missing Blocklist sub-tab in Messages');
      bl.click();
    })()`);
    await cdp.waitUntil(`!!document.querySelector('.bl-wrap')`, 'return to Blocklist panel');
    // Return to main Vibarr shell via the <- Vibarr button at the top of the side menu.
    await cdp.evalJS(`document.querySelector('.as-menu .as-back').click()`);
    await cdp.waitUntil(`!document.querySelector('.as-shell') && !!document.querySelector('.topbar')`, 'return from Downloads app to Vibarr shell');
    console.log('[e2e] PASS: Downloads app menu, strict History filters/search, Messages Blocklist+EventLog, and <- Vibarr navigation verified');

    if (cdp.pageErrors.length > 0 || cdp.consoleErrors.length > 0) {
      throw new Error(`Browser errors detected: page=${JSON.stringify(cdp.pageErrors)} console=${JSON.stringify(cdp.consoleErrors)}`);
    }
    console.log('[e2e] ALL BROWSER SMOKE CHECKS PASSED WITH 0 ERRORS');
  } finally {
    cdp?.close();
    try { chromeProc?.kill('SIGTERM'); } catch {}
    try { serverProc?.kill('SIGTERM'); } catch {}
    try { fs.rmSync(tmpDir, { recursive: true, force: true }); } catch {}
  }
}

main().catch((err) => {
  console.error('[e2e] FAILED:', err);
  process.exit(1);
});
