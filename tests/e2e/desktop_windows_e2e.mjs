/**
 * End-to-end verification & screenshot suite for the Windows Tauri desktop app (yapper.exe).
 *
 * Launches the real compiled Windows binary (WebView2) with remote debugging enabled and
 * drives it directly over CDP via Playwright against a local blurt-server (PostgreSQL +
 * ci-mock-services for OSS V4, OIDC & DashScope).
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
import { createRequire } from 'node:module';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(__dirname, '../..');
const reviewRequire = createRequire(path.join(REPO_ROOT, 'web/packages/review/package.json'));
const { chromium } = reviewRequire('@playwright/test');

const SERVER_URL = (process.env.SERVER_URL || 'http://127.0.0.1:8080').replace(/\/+$/, '');
const APP_BIN = path.resolve(process.env.YAPPER_APP || 'apps/desktop/src-tauri/target/debug/yapper.exe');
const SCREENSHOT_DIR = path.resolve(process.env.SCREENSHOT_DIR || 'e2e-windows-screenshots');
const CDP_PORT = Number(process.env.CDP_PORT || 9222);

fs.mkdirSync(SCREENSHOT_DIR, { recursive: true });
assert.ok(fs.existsSync(APP_BIN), `Yapper binary not found: ${APP_BIN}`);

const SAMPLE_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);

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

  // Upload a real screenshot attachment to Mock OSS V4
  const sha = crypto.createHash('sha256').update(SAMPLE_PNG).digest('hex');
  const pre = await apiJson(`${SERVER_URL}/api/v1/storage/presign-upload`, {
    method: 'POST',
    headers,
    body: JSON.stringify({
      category: 'screenshot',
      filename: 'win-seed.png',
      content_type: 'image/png',
      size_bytes: SAMPLE_PNG.length,
      sha256: sha,
    }),
  });
  assert.equal(pre.status, 200, `seed presign failed: ${pre.text}`);
  const put = await fetch(pre.json.upload_url, {
    method: 'PUT',
    headers: pre.json.headers || { 'Content-Type': 'image/png' },
    body: SAMPLE_PNG,
  });
  assert.equal(put.status, 200, `seed OSS PUT failed: ${put.status}`);
  const etag = (put.headers.get('etag') || '').replace(/"/g, '');
  await apiJson(`${SERVER_URL}/api/v1/storage/commit`, {
    method: 'POST',
    headers,
    body: JSON.stringify({ file_id: pre.json.file_id, etag, size_bytes: SAMPLE_PNG.length }),
  });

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
      attachments: [{ file_id: pre.json.file_id, kind: 'frame' }],
    }),
  });
  assert.equal(item.status, 201, `seed item failed: ${item.text}`);
  return { project: proj.json.project, item: item.json.item };
}

async function waitForCDP(port, child, timeoutMs = 45000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (child.exitCode !== null) {
      throw new Error(`yapper.exe exited early with code ${child.exitCode}`);
    }
    try {
      const res = await fetch(`http://127.0.0.1:${port}/json/version`);
      if (res.ok) {
        return await res.json();
      }
    } catch {
      // keep polling
    }
    await new Promise((r) => setTimeout(r, 400));
  }
  throw new Error(`Timed out waiting for WebView2 CDP on http://127.0.0.1:${port}`);
}

async function snap(page, filename, description) {
  await page.screenshot({ path: path.join(SCREENSHOT_DIR, filename) });
  manifest.push({ file: filename, description });
  console.log(`[screenshot] ${filename} — ${description}`);
}

async function run() {
  const seeded = await seedCloudData();
  console.log(`Seeded project ${seeded.project.id} and item ${seeded.item.id}`);

  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'yapper-win-e2e-'));
  const yapperHome = path.join(scratch, '.yapper');
  const workspace = path.join(scratch, 'Yapper');
  const wv2Dir = path.join(scratch, 'wv2');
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
    BLURT_QUIT_ON_CLOSE: '1',
    BLURT_NO_ISLAND: '1',
    BLURT_NO_TRAY: '1',
    BLURT_LANG: 'en',
    WEBVIEW2_USER_DATA_FOLDER: wv2Dir,
    WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS: `--remote-debugging-port=${CDP_PORT} --disable-gpu --no-first-run`,
  };

  console.log(`Launching ${APP_BIN} with WebView2 CDP on port ${CDP_PORT}...`);
  const child = spawn(APP_BIN, [], { env, stdio: ['ignore', 'pipe', 'pipe'] });
  child.stdout.on('data', (d) => process.stdout.write(`[yapper stdout] ${d}`));
  child.stderr.on('data', (d) => process.stderr.write(`[yapper stderr] ${d}`));

  let browser;
  try {
    const versionInfo = await waitForCDP(CDP_PORT, child);
    console.log('WebView2 CDP ready:', versionInfo.Browser || versionInfo['User-Agent'] || 'connected');

    browser = await chromium.connectOverCDP(`http://127.0.0.1:${CDP_PORT}`);
    // Wait for main Yapper window page
    let page = null;
    const deadline = Date.now() + 25000;
    while (Date.now() < deadline && !page) {
      for (const ctx of browser.contexts()) {
        for (const p of ctx.pages()) {
          const u = p.url();
          if (u && !u.includes('/overlays/') && (u.includes('tauri.localhost') || u.startsWith('http'))) {
            page = p;
            break;
          }
        }
        if (page) break;
      }
      if (!page) await new Promise((r) => setTimeout(r, 300));
    }
    assert.ok(page, 'Could not find main Yapper WebView2 page via CDP');
    console.log('Attached to main WebView2 page:', page.url());

    // 1. Signed-out Login Gate
    await page.getByTestId('team-login-gate').waitFor({ state: 'visible', timeout: 25000 });
    await page.getByTestId('team-server-url').fill(SERVER_URL);
    await page.locator('.team-dev-form input[type="email"]').waitFor({ state: 'visible', timeout: 15000 });
    await snap(page, '01-windows-login-gate.png', 'Windows Yapper signed-out Team Cloud Login Gate');

    // 2. Sign in via Dev Login
    await page.locator('.team-dev-form input[type="email"]').fill('admin@yapper.local');
    await page.locator('.team-dev-form input[type="text"]').fill('Windows CI User');
    await page.locator('.team-dev-form button[type="submit"]').click();

    // Dismiss post-login Welcome onboarding if shown, then wait for main workspace
    const wsDeadline = Date.now() + 35000;
    while (Date.now() < wsDeadline) {
      const skipBtn = page.getByTestId('welcome-skip');
      if (await skipBtn.isVisible().catch(() => false)) {
        await skipBtn.click();
      }
      const listVisible = await page.getByTestId('list').isVisible().catch(() => false);
      const gateVisible = await page.getByTestId('team-login-gate').isVisible().catch(() => false);
      if (listVisible && !gateVisible) break;
      await new Promise((r) => setTimeout(r, 300));
    }
    await page.getByTestId('list').waitFor({ state: 'visible', timeout: 10000 });
    await page.waitForTimeout(1000);
    await snap(page, '02-windows-workspace.png', 'Windows Yapper signed-in Team Cloud workspace');

    // 3. Create a new Cloud Project via centered modal sheet
    await page.getByTestId('new-project').click();
    await page.getByTestId('new-project-sheet').waitFor({ state: 'visible', timeout: 10000 });
    await page.getByTestId('new-project-name').fill('Windows Desktop Project');
    await snap(page, '03-windows-new-project-modal.png', 'Centered New Cloud Project modal sheet');
    await page.getByTestId('new-project-submit').click();
    await page.getByTestId('new-project-sheet').waitFor({ state: 'hidden', timeout: 15000 });
    await page.waitForTimeout(1000);
    await snap(page, '04-windows-project-created.png', 'Cloud project created and listed in sidebar');

    // 4. Open seeded cloud project and view synced item in Review pane
    const seededNav = page.getByTestId(`nav-project-${seeded.project.id}`);
    await seededNav.waitFor({ state: 'visible', timeout: 30000 });
    await seededNav.click();

    const firstRow = page.getByTestId('item-row').first();
    await firstRow.waitFor({ state: 'visible', timeout: 30000 });
    await firstRow.click();
    await page.waitForTimeout(1200);
    await snap(page, '05-windows-item-detail.png', 'Synced Team Cloud item opened in Review pane');

    // 5. Open Settings -> Account and create an MCP token
    await page.getByTestId('nav-settings').click();
    await page.getByTestId('mcp-create-token').waitFor({ state: 'visible', timeout: 15000 });
    await page.getByTestId('mcp-create-token').click();
    const tokenEl = page.getByTestId('mcp-fresh-token-value');
    await tokenEl.waitFor({ state: 'visible', timeout: 15000 });
    const freshToken = ((await tokenEl.textContent()) || '').trim();
    assert.ok(freshToken.startsWith('blt_mcp_'), `unexpected MCP token: ${freshToken}`);
    await snap(page, '06-windows-settings-account-mcp.png', 'Settings -> Account showing quota and newly minted MCP token');

    fs.writeFileSync(
      path.join(SCREENSHOT_DIR, 'manifest.json'),
      JSON.stringify({ ok: true, platform: 'windows', screenshots: manifest }, null, 2),
    );
    console.log(`\n✅ Windows Desktop E2E passed! ${manifest.length} screenshots saved to ${SCREENSHOT_DIR}`);
  } catch (err) {
    if (browser) {
      try {
        const p = browser.contexts()[0]?.pages()[0];
        if (p) await snap(p, '99-failure-state.png', 'Failure screenshot');
      } catch {
        // ignore
      }
    }
    throw err;
  } finally {
    if (browser) {
      await browser.close().catch(() => {});
    }
    child.kill();
  }
}

run().catch((err) => {
  console.error('❌ Windows Desktop E2E failed:', err);
  process.exit(1);
});
