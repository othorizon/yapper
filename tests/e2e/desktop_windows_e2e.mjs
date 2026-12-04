/**
 * End-to-end verification & screenshot suite for the Windows Tauri desktop app (yapper.exe).
 *
 * Drives the real compiled Windows binary through tauri-driver + msedgedriver against a
 * local blurt-server (with PostgreSQL + ci-mock-services for OSS V4, OIDC & DashScope).
 *
 * Usage (from apps/desktop where selenium-webdriver is installed):
 *   YAPPER_APP=src-tauri/target/release/yapper.exe \
 *   SERVER_URL=http://127.0.0.1:8080 \
 *   SCREENSHOT_DIR=../../e2e-windows-screenshots \
 *   node ../../tests/e2e/desktop_windows_e2e.mjs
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
const desktopRequire = createRequire(path.join(REPO_ROOT, 'apps/desktop/package.json'));
const { Builder, By, Capabilities } = desktopRequire('selenium-webdriver');

const SERVER_URL = (process.env.SERVER_URL || 'http://127.0.0.1:8080').replace(/\/+$/, '');
const APP_BIN = path.resolve(process.env.YAPPER_APP || 'src-tauri/target/release/yapper.exe');
const SCREENSHOT_DIR = path.resolve(process.env.SCREENSHOT_DIR || 'e2e-windows-screenshots');
const TAURI_DRIVER = process.env.TAURI_DRIVER || 'tauri-driver';
const NATIVE_DRIVER = process.env.EDGE_DRIVER || '';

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

async function waitFor(fn, label, timeoutMs = 25000) {
  const deadline = Date.now() + timeoutMs;
  let lastErr;
  while (Date.now() < deadline) {
    try {
      const res = await fn();
      if (res) return res;
    } catch (e) {
      lastErr = e;
    }
    await new Promise((r) => setTimeout(r, 300));
  }
  throw new Error(`Timed out waiting for ${label} (last error: ${lastErr})`);
}

async function snap(wd, filename, description) {
  const b64 = await wd.takeScreenshot();
  fs.writeFileSync(path.join(SCREENSHOT_DIR, filename), b64, 'base64');
  manifest.push({ file: filename, description });
  console.log(`[screenshot] ${filename} — ${description}`);
}

async function run() {
  const seeded = await seedCloudData();
  console.log(`Seeded project ${seeded.project.id} and item ${seeded.item.id}`);

  const scratch = fs.mkdtempSync(path.join(os.tmpdir(), 'yapper-win-e2e-'));
  const yapperHome = path.join(scratch, '.yapper');
  const workspace = path.join(scratch, 'Yapper');
  fs.mkdirSync(yapperHome, { recursive: true });
  fs.mkdirSync(workspace, { recursive: true });

  const driverArgs = [];
  if (NATIVE_DRIVER) {
    driverArgs.push('--native-driver', NATIVE_DRIVER);
  }
  const env = {
    ...process.env,
    BLURT_HOME: yapperHome,
    YAPPER_HOME: yapperHome,
    BLURT_WORKSPACE: workspace,
    YAPPER_WORKSPACE: workspace,
    BLURT_TEAM_SERVER_URL: SERVER_URL,
    BLURT_QUIT_ON_CLOSE: '1',
    BLURT_NO_ISLAND: '1',
    BLURT_LANG: 'en',
  };

  const driver = spawn(TAURI_DRIVER, driverArgs, { env, stdio: ['ignore', 'inherit', 'inherit'] });
  await new Promise((r) => setTimeout(r, 2500));

  const caps = new Capabilities();
  caps.set('tauri:options', { application: APP_BIN });
  caps.setBrowserName('wry');
  const wd = await new Builder().withCapabilities(caps).usingServer('http://127.0.0.1:4444/').build();

  try {
    // 1. Verify signed-out Login Gate renders
    await waitFor(
      async () => (await wd.findElements(By.css('[data-testid="team-login-gate"]'))).length > 0,
      'team-login-gate',
    );
    const urlInput = await wd.findElement(By.css('[data-testid="team-server-url"]'));
    await urlInput.clear();
    await urlInput.sendKeys(SERVER_URL);

    // Wait for /api/v1/auth/providers to show dev login form
    await waitFor(
      async () => (await wd.findElements(By.css('.team-dev-form input[type="email"]'))).length > 0,
      'dev login form',
    );
    await snap(wd, '01-windows-login-gate.png', 'Windows Yapper signed-out Team Cloud Login Gate');

    // 2. Sign in via Dev Login
    await wd.findElement(By.css('.team-dev-form input[type="email"]')).sendKeys('admin@yapper.local');
    await wd.findElement(By.css('.team-dev-form input[type="text"]')).sendKeys('Windows CI User');
    await wd.findElement(By.css('.team-dev-form button[type="submit"]')).click();

    // Dismiss post-login Welcome onboarding if shown
    await waitFor(async () => {
      const skip = await wd.findElements(By.css('[data-testid="welcome-skip"]'));
      if (skip.length > 0) {
        await skip[0].click();
        return false;
      }
      const gate = await wd.findElements(By.css('[data-testid="team-login-gate"]'));
      const list = await wd.findElements(By.css('[data-testid="list"]'));
      return gate.length === 0 && list.length > 0;
    }, 'signed-in main workspace', 35000);

    await new Promise((r) => setTimeout(r, 1200));
    await snap(wd, '02-windows-workspace.png', 'Windows Yapper signed-in Team Cloud workspace');

    // 3. Create a new Cloud Project from the sidebar
    await wd.findElement(By.css('[data-testid="new-project"]')).click();
    await waitFor(
      async () => (await wd.findElements(By.css('[data-testid="new-project-sheet"]'))).length > 0,
      'new-project-sheet',
    );
    await wd.findElement(By.css('[data-testid="new-project-name"]')).sendKeys('Windows Desktop Project');
    await snap(wd, '03-windows-new-project-modal.png', 'Centered New Cloud Project modal sheet');
    await wd.findElement(By.css('[data-testid="new-project-submit"]')).click();

    await waitFor(
      async () => (await wd.findElements(By.css('[data-testid="new-project-sheet"]'))).length === 0,
      'new-project-sheet close',
    );
    await new Promise((r) => setTimeout(r, 1000));
    await snap(wd, '04-windows-project-created.png', 'Cloud project created and listed in sidebar');

    // 4. Open the seeded cloud project and click the synced item
    const seededNav = await waitFor(
      async () => {
        const els = await wd.findElements(By.css(`[data-testid="nav-project-${seeded.project.id}"]`));
        return els.length > 0 ? els[0] : null;
      },
      'seeded cloud project in sidebar',
      30000,
    );
    await seededNav.click();

    const itemRow = await waitFor(
      async () => {
        const rows = await wd.findElements(By.css('[data-testid="item-row"]'));
        return rows.length > 0 ? rows[0] : null;
      },
      'synced item row',
      30000,
    );
    await itemRow.click();
    await new Promise((r) => setTimeout(r, 1200));
    await snap(wd, '05-windows-item-detail.png', 'Synced Team Cloud item opened in Review pane');

    // 5. Open Settings -> Account and create an MCP token
    await wd.findElement(By.css('[data-testid="nav-settings"]')).click();
    await waitFor(
      async () => (await wd.findElements(By.css('[data-testid="mcp-create-token"]'))).length > 0,
      'Settings Account pane',
      15000,
    );
    await wd.findElement(By.css('[data-testid="mcp-create-token"]')).click();
    const freshToken = await waitFor(async () => {
      const els = await wd.findElements(By.css('[data-testid="mcp-fresh-token-value"]'));
      if (els.length === 0) return null;
      const txt = (await wd.executeScript('return arguments[0].textContent;', els[0])) || '';
      return txt.trim().startsWith('blt_mcp_') ? txt.trim() : null;
    }, 'fresh MCP token banner');
    assert.ok(freshToken.startsWith('blt_mcp_'));
    await snap(wd, '06-windows-settings-account-mcp.png', 'Settings -> Account showing quota and newly minted MCP token');

    fs.writeFileSync(
      path.join(SCREENSHOT_DIR, 'manifest.json'),
      JSON.stringify({ ok: true, platform: 'windows', screenshots: manifest }, null, 2),
    );
    console.log(`\n✅ Windows Desktop E2E passed! ${manifest.length} screenshots saved to ${SCREENSHOT_DIR}`);
  } catch (err) {
    try {
      await snap(wd, '99-failure-state.png', 'Failure screenshot');
    } catch {
      // ignore
    }
    throw err;
  } finally {
    try {
      await wd.quit();
    } catch {
      // ignore
    }
    driver.kill();
  }
}

run().catch((err) => {
  console.error('❌ Windows Desktop E2E failed:', err);
  process.exit(1);
});
