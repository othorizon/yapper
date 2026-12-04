/**
 * End-to-end verification & screenshot suite for the Windows Tauri desktop app (yapper.exe).
 *
 * Uses Yapper's built-in BLURT_TEST_EVAL harness and WebView2's native ICoreWebView2::CapturePreview
 * (!SNAPSHOT) to drive the real compiled Windows binary against a local blurt-server (PostgreSQL +
 * ci-mock-services for OSS V4, OIDC & DashScope) — zero msedgedriver/CDP version or elevation issues.
 *
 * Usage:
 *   YAPPER_APP=apps/desktop/src-tauri/target/debug/yapper.exe \
 *   SERVER_URL=http://127.0.0.1:8080 \
 *   SCREENSHOT_DIR=./e2e-windows-screenshots \
 *   node tests/e2e/desktop_windows_e2e.mjs
 */

import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

const SERVER_URL = (process.env.SERVER_URL || 'http://127.0.0.1:8080').replace(/\/+$/, '');
const APP_BIN = path.resolve(process.env.YAPPER_APP || 'apps/desktop/src-tauri/target/debug/yapper.exe');
const SCREENSHOT_DIR = path.resolve(process.env.SCREENSHOT_DIR || 'e2e-windows-screenshots');

fs.mkdirSync(SCREENSHOT_DIR, { recursive: true });
assert.ok(fs.existsSync(APP_BIN), `Yapper binary not found: ${APP_BIN}`);

const SAMPLE_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);

function makeSampleWav(seconds = 0.25, sampleRate = 16000) {
  const numSamples = Math.floor(seconds * sampleRate);
  const dataSize = numSamples * 2;
  const buf = Buffer.alloc(44 + dataSize);
  buf.write('RIFF', 0);
  buf.writeUInt32LE(36 + dataSize, 4);
  buf.write('WAVE', 8);
  buf.write('fmt ', 12);
  buf.writeUInt32LE(16, 16); // PCM chunk size
  buf.writeUInt16LE(1, 20); // PCM format
  buf.writeUInt16LE(1, 22); // mono
  buf.writeUInt32LE(sampleRate, 24);
  buf.writeUInt32LE(sampleRate * 2, 28);
  buf.writeUInt16LE(2, 32);
  buf.writeUInt16LE(16, 34);
  buf.write('data', 36);
  buf.writeUInt32LE(dataSize, 40);
  for (let i = 0; i < numSamples; i++) {
    const sample = Math.round(Math.sin((2 * Math.PI * 440 * i) / sampleRate) * 6000);
    buf.writeInt16LE(sample, 44 + i * 2);
  }
  return buf;
}

const SAMPLE_WAV = makeSampleWav();

const manifest = [];

async function apiJson(url, opts = {}) {
  const res = await fetch(url, opts);
  const text = await res.text();
  let json = null;
  try {
    json = JSON.parse(text);
  } catch {
    // ignore
  }
  return { status: res.status, json, text };
}

async function seedCloudData() {
  const login = await apiJson(`${SERVER_URL}/api/v1/auth/dev-login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ email: 'admin@yapper.local', display_name: 'Windows CI User' }),
  });
  assert.equal(login.status, 200, `seed dev-login failed: ${login.text}`);
  const headers = {
    Authorization: `Bearer ${login.json.tokens.access_token}`,
    'Content-Type': 'application/json',
  };

  // Upload a real screenshot + per-frame voice memo WAV to Mock OSS V4
  const uploadSeedFile = async (category, filename, contentType, data) => {
    const sha = crypto.createHash('sha256').update(data).digest('hex');
    const pre = await apiJson(`${SERVER_URL}/api/v1/storage/presign-upload`, {
      method: 'POST',
      headers,
      body: JSON.stringify({
        category,
        filename,
        content_type: contentType,
        size_bytes: data.length,
        sha256: sha,
      }),
    });
    assert.equal(pre.status, 200, `seed presign (${filename}) failed: ${pre.text}`);
    const put = await fetch(pre.json.upload_url, {
      method: 'PUT',
      headers: pre.json.headers || { 'Content-Type': contentType },
      body: data,
    });
    assert.equal(put.status, 200, `seed OSS PUT (${filename}) failed: ${put.status}`);
    const etag = (put.headers.get('etag') || '').replace(/"/g, '');
    await apiJson(`${SERVER_URL}/api/v1/storage/commit`, {
      method: 'POST',
      headers,
      body: JSON.stringify({ file_id: pre.json.file_id, etag, size_bytes: data.length }),
    });
    return pre.json.file_id;
  };

  const frameFileId = await uploadSeedFile('screenshot', 'win-seed.png', 'image/png', SAMPLE_PNG);
  const voiceFileId = await uploadSeedFile('voice_memo', 'win-seed-voice.wav', 'audio/wav', SAMPLE_WAV);

  const proj = await apiJson(`${SERVER_URL}/api/v1/projects`, {
    method: 'POST',
    headers,
    body: JSON.stringify({ name: 'Seeded Cloud Project', description: 'Seeded for Windows E2E' }),
  });
  assert.equal(proj.status, 201, `seed project failed: ${proj.text}`);

  const item = await apiJson(`${SERVER_URL}/api/v1/items`, {
    method: 'POST',
    headers,
    body: JSON.stringify({
      project_id: proj.json.project.id,
      title: 'Windows E2E Synced Item',
      kind: 'issue',
      body_md: 'Verified synced from local Team Cloud server onto Windows desktop client.',
      attachments: [
        {
          file_id: frameFileId,
          kind: 'frame',
          filename: 'win-seed.png',
          t: 14,
          text: 'Modal stays open',
          note: 'Save button contrast is too low in dark mode.',
          voice_file_id: voiceFileId,
        },
      ],
    }),
  });
  assert.equal(item.status, 201, `seed item failed: ${item.text}`);
  return { project: proj.json.project, item: item.json.item };
}

class EvalBridge {
  constructor(evalFile, child) {
    this.evalFile = evalFile;
    this.outFile = evalFile.replace(/\.[^.]+$/, '.out');
    this.child = child;
    this.seq = 0;
    this.cursor = 0;
  }

  readNewLines() {
    if (!fs.existsSync(this.outFile)) return [];
    const raw = fs.readFileSync(this.outFile, 'utf-8');
    const lines = raw.split(/\r?\n/).filter(Boolean);
    const fresh = lines.slice(this.cursor);
    this.cursor = lines.length;
    return fresh.map((l) => {
      try {
        return JSON.parse(l);
      } catch {
        return { raw: l };
      }
    });
  }

  async waitForEvent(pred, label, timeoutMs = 30000) {
    const deadline = Date.now() + timeoutMs;
    const seen = [];
    while (Date.now() < deadline) {
      if (this.child.exitCode !== null) {
        throw new Error(`yapper.exe exited early (${this.child.exitCode}) while waiting for ${label}`);
      }
      for (const ev of this.readNewLines()) {
        seen.push(ev);
        if (pred(ev)) return ev;
      }
      await new Promise((r) => setTimeout(r, 150));
    }
    throw new Error(`Timed out waiting for ${label}; recent events: ${JSON.stringify(seen.slice(-5))}`);
  }

  sendRaw(windowLabel, body) {
    fs.writeFileSync(this.evalFile, `${windowLabel}\n${body}`, 'utf-8');
  }

  async evalJS(jsBody, label, timeoutMs = 30000) {
    const id = ++this.seq;
    const wrapped = `
      /* seq:${id} */
      (async () => {
        const __emit = (obj) => window.__TAURI_INTERNALS__.invoke('plugin:event|emit', {
          event: 'blurt://test-result',
          payload: Object.assign({ id: ${id} }, obj),
        });
        const __setInput = (el, val) => {
          const desc = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value');
          desc.set.call(el, val);
          el.dispatchEvent(new Event('input', { bubbles: true }));
          el.dispatchEvent(new Event('change', { bubbles: true }));
        };
        const __waitSel = async (sel, ms = 20000) => {
          const end = Date.now() + ms;
          while (Date.now() < end) {
            const el = document.querySelector(sel);
            if (el) return el;
            await new Promise((r) => setTimeout(r, 150));
          }
          throw new Error('selector timeout: ' + sel);
        };
        try {
          const result = await (async () => { ${jsBody} })();
          await __emit({ ok: true, result: result ?? null });
        } catch (err) {
          await __emit({ ok: false, error: String(err && err.stack || err) });
        }
      })();
    `;
    this.sendRaw('main', wrapped);
    const ev = await this.waitForEvent((e) => e && e.id === id, label, timeoutMs);
    if (!ev.ok) {
      throw new Error(`evalJS(${label}) failed: ${ev.error}`);
    }
    return ev.result;
  }

  async snap(filename, description) {
    const dest = path.join(SCREENSHOT_DIR, filename);
    this.sendRaw('main', `!SNAPSHOT ${dest}`);
    const ev = await this.waitForEvent((e) => e && e.event === 'snapshot', `snapshot ${filename}`, 25000);
    assert.ok(ev.ok && fs.existsSync(dest) && fs.statSync(dest).size > 500, `snapshot failed: ${JSON.stringify(ev)}`);
    manifest.push({ file: filename, description, bytes: ev.bytes });
    console.log(`[screenshot] ${filename} (${ev.bytes} bytes) — ${description}`);
  }
}

async function run() {
  const seeded = await seedCloudData();
  console.log(`Seeded project ${seeded.project.id} and item ${seeded.item.id}`);

  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'yapper-win-e2e-'));
  const yapperHome = path.join(scratch, '.yapper');
  const workspace = path.join(scratch, 'Yapper');
  const wv2Dir = path.join(scratch, 'wv2');
  const evalFile = path.join(scratch, 'eval.js');
  fs.mkdirSync(yapperHome, { recursive: true });
  fs.mkdirSync(workspace, { recursive: true });
  fs.mkdirSync(wv2Dir, { recursive: true });

  const env = {
    ...process.env,
    BLURT_HOME: yapperHome,
    YAPPER_HOME: yapperHome,
    BLURT_WORKSPACE: workspace,
    YAPPER_WORKSPACE: workspace,
    BLURT_TEAM_SERVER_URL: SERVER_URL,
    BLURT_TEST_EVAL: evalFile,
    BLURT_QUIT_ON_CLOSE: '1',
    BLURT_NO_ISLAND: '1',
    BLURT_NO_TRAY: '1',
    BLURT_NO_DICTATION: '1',
    BLURT_NO_SETUP: '1',
    BLURT_LANG: 'en',
    WEBVIEW2_USER_DATA_FOLDER: wv2Dir,
  };

  console.log(`Launching ${APP_BIN} with BLURT_TEST_EVAL=${evalFile}...`);
  const child = spawn(APP_BIN, [], { env, stdio: ['ignore', 'pipe', 'pipe'] });
  child.stdout.on('data', (d) => process.stdout.write(`[yapper stdout] ${d}`));
  child.stderr.on('data', (d) => process.stderr.write(`[yapper stderr] ${d}`));

  const bridge = new EvalBridge(evalFile, child);

  try {
    await bridge.waitForEvent((e) => e && e.event === 'ready', 'yapper ready', 35000);
    console.log('[ok] yapper.exe setup ready');
    await new Promise((r) => setTimeout(r, 1500));

    // 1. Signed-out Login Gate
    await bridge.evalJS(
      `
        await __waitSel('[data-testid="team-login-gate"]', 25000);
        const urlInput = await __waitSel('[data-testid="team-server-url"]', 10000);
        __setInput(urlInput, ${JSON.stringify(SERVER_URL)});
        await __waitSel('.team-dev-form input[type="email"]', 15000);
        return 'login-gate-ready';
      `,
      'wait login gate',
      35000,
    );
    await new Promise((r) => setTimeout(r, 400));
    await bridge.snap('01-windows-login-gate.png', 'Windows Yapper signed-out Team Cloud Login Gate');

    // 2. Sign in via Dev Login & dismiss post-login Welcome onboarding if shown
    await bridge.evalJS(
      `
        __setInput(document.querySelector('.team-dev-form input[type="email"]'), 'admin@yapper.local');
        __setInput(document.querySelector('.team-dev-form input[type="text"]'), 'Windows CI User');
        document.querySelector('.team-dev-form button[type="submit"]').click();
        const end = Date.now() + 30000;
        while (Date.now() < end) {
          const skip = document.querySelector('[data-testid="welcome-skip"]');
          if (skip) skip.click();
          if (document.querySelector('[data-testid="new-project"]') && !document.querySelector('[data-testid="team-login-gate"]')) {
            await window.__TAURI_INTERNALS__.invoke('team_sync_now').catch(() => {});
            return 'signed-in';
          }
          await new Promise((r) => setTimeout(r, 250));
        }
        throw new Error('timed out waiting for signed-in workspace');
      `,
      'sign in via dev-login',
      40000,
    );
    await new Promise((r) => setTimeout(r, 1200));
    await bridge.snap('02-windows-workspace.png', 'Windows Yapper signed-in Team Cloud workspace');

    // 3. Open centered New Cloud Project modal sheet
    await bridge.evalJS(
      `
        (await __waitSel('[data-testid="new-project"]', 10000)).click();
        await __waitSel('[data-testid="new-project-sheet"]', 10000);
        __setInput(await __waitSel('[data-testid="new-project-name"]', 5000), 'Windows Desktop Project');
        return 'modal-open';
      `,
      'open new project modal',
      20000,
    );
    await new Promise((r) => setTimeout(r, 400));
    await bridge.snap('03-windows-new-project-modal.png', 'Centered New Cloud Project modal sheet');

    // 4. Submit new project & wait for sidebar update
    await bridge.evalJS(
      `
        document.querySelector('[data-testid="new-project-submit"]').click();
        const end = Date.now() + 15000;
        while (Date.now() < end) {
          if (!document.querySelector('[data-testid="new-project-sheet"]')) return 'created';
          await new Promise((r) => setTimeout(r, 150));
        }
        throw new Error('new-project-sheet did not close');
      `,
      'submit new project',
      25000,
    );
    await new Promise((r) => setTimeout(r, 1200));
    await bridge.snap('04-windows-project-created.png', 'Cloud project created and listed in sidebar');

    // 5. Open seeded cloud project, click synced item, and verify per-frame screenshot note + voice player
    const shotVoiceCheck = await bridge.evalJS(
      `
        const nav = await __waitSel('[data-testid="nav-project-${seeded.project.id}"]', 30000);
        nav.click();
        const row = await __waitSel('[data-testid="item-row"]', 30000);
        row.click();
        const noteCard = await __waitSel('[data-testid="frame-note"]', 25000);
        const typedEl = await __waitSel('[data-testid="frame-note-typed"]', 10000);
        const bodyEl = await __waitSel('[data-testid="frame-note-body"]', 10000);
        const audioEl = await __waitSel('[data-testid="frame-voice"] audio', 10000);
        noteCard.scrollIntoView({ block: 'center' });
        return {
          typed: (typedEl.textContent || '').trim(),
          body: (bodyEl.textContent || '').trim(),
          audioSrc: audioEl.getAttribute('src') || '',
        };
      `,
      'open seeded item and verify frame voice note',
      45000,
    );
    assert.ok(
      shotVoiceCheck.typed.includes('Modal stays open'),
      `expected typed frame note, got: ${JSON.stringify(shotVoiceCheck)}`,
    );
    assert.ok(
      shotVoiceCheck.body.includes('Save button contrast is too low in dark mode.'),
      `expected voice transcript note, got: ${JSON.stringify(shotVoiceCheck)}`,
    );
    assert.ok(
      shotVoiceCheck.audioSrc.includes('cloud-voice-01.wav'),
      `expected downloaded frame voice wav src, got: ${JSON.stringify(shotVoiceCheck)}`,
    );
    await new Promise((r) => setTimeout(r, 800));
    await bridge.snap('05-windows-item-detail.png', 'Synced Team Cloud item opened in Review pane with per-frame screenshot note and voice player');

    // 6. Open Settings -> Account and mint a fresh MCP token
    const freshToken = await bridge.evalJS(
      `
        (await __waitSel('[data-testid="nav-settings"]', 10000)).click();
        (await __waitSel('[data-testid="settings-tab-account"]', 10000)).click();
        (await __waitSel('[data-testid="mcp-create-token"]', 15000)).click();
        const tok = await __waitSel('[data-testid="mcp-fresh-token-value"]', 15000);
        return (tok.textContent || '').trim();
      `,
      'mint mcp token in settings',
      30000,
    );
    assert.ok(String(freshToken).startsWith('blt_mcp_'), `unexpected MCP token: ${freshToken}`);
    await new Promise((r) => setTimeout(r, 500));
    await bridge.snap('06-windows-settings-account-mcp.png', 'Settings -> Account showing quota and newly minted MCP token');

    fs.writeFileSync(
      path.join(SCREENSHOT_DIR, 'manifest.json'),
      JSON.stringify({ ok: true, platform: 'windows', screenshots: manifest }, null, 2),
    );
    console.log(`\n✅ Windows Desktop E2E passed! ${manifest.length} screenshots saved to ${SCREENSHOT_DIR}`);
  } catch (err) {
    try {
      await bridge.snap('99-failure-state.png', 'Failure screenshot');
    } catch {
      // ignore
    }
    throw err;
  } finally {
    try {
      bridge.sendRaw('main', '!QUIT');
      await new Promise((r) => setTimeout(r, 800));
    } catch {
      // ignore
    }
    child.kill();
  }
}

run().catch((err) => {
  console.error('❌ Windows Desktop E2E failed:', err);
  process.exit(1);
});
