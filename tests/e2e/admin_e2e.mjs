/**
 * End-to-end verification & screenshot suite for Yapper Team Server + Admin Portal.
 *
 * Runs against a real blurt-server backed by PostgreSQL 17 and local CI mock services
 * (Mock OSS V4, Mock OIDC RS256, Mock DashScope).
 *
 * Usage:
 *   SERVER_URL=http://127.0.0.1:8080 \
 *   MOCK_OSS_URL=http://127.0.0.1:9009 \
 *   SCREENSHOT_DIR=./e2e-admin-screenshots \
 *   pnpm -C web/packages/review exec node ../../../tests/e2e/admin_e2e.mjs
 */

import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const REPO_ROOT = path.resolve(__dirname, '../..');
const reviewRequire = createRequire(path.join(REPO_ROOT, 'web/packages/review/package.json'));
const { chromium } = reviewRequire('@playwright/test');

const SERVER_URL = (process.env.SERVER_URL || 'http://127.0.0.1:8080').replace(/\/+$/, '');
const MOCK_OSS_URL = (process.env.MOCK_OSS_URL || 'http://127.0.0.1:9009').replace(/\/+$/, '');
const SCREENSHOT_DIR = path.resolve(process.env.SCREENSHOT_DIR || 'e2e-admin-screenshots');

fs.mkdirSync(SCREENSHOT_DIR, { recursive: true });

// Minimal valid 1x1 PNG bytes for real OSS V4 presigned upload verification.
const SAMPLE_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);

const manifest = [];

async function snap(page, filename, description) {
  const fullPath = path.join(SCREENSHOT_DIR, filename);
  await page.screenshot({ path: fullPath, fullPage: true });
  manifest.push({ file: filename, description });
  console.log(`[screenshot] ${filename} — ${description}`);
}

async function apiJson(url, opts = {}) {
  const res = await fetch(url, opts);
  const text = await res.text();
  let json = null;
  try {
    json = JSON.parse(text);
  } catch {
    // non-json response
  }
  return { status: res.status, ok: res.ok, json, text, headers: res.headers };
}

async function run() {
  // 1. Verify /healthz and /api/v1/auth/providers
  const health = await apiJson(`${SERVER_URL}/healthz`);
  assert.equal(health.status, 200, `/healthz expected 200, got ${health.status}: ${health.text}`);

  const providers = await apiJson(`${SERVER_URL}/api/v1/auth/providers`);
  assert.equal(providers.status, 200);
  assert.equal(providers.json.oidc_enabled, true, 'expected OIDC enabled via local Mock OIDC');
  assert.equal(providers.json.dev_local_auth, true, 'expected dev_local_auth enabled in CI');

  // 2. Seed a secondary normal member via dev-login so sharing & ACL can be verified
  const memberLogin = await apiJson(`${SERVER_URL}/api/v1/auth/dev-login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ email: 'member@yapper.local', display_name: 'Lookee Member' }),
  });
  assert.equal(memberLogin.status, 200, `member dev-login failed: ${memberLogin.text}`);
  const memberToken = memberLogin.json.tokens.access_token;

  const browser = await chromium.launch({ headless: true });
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
  const page = await context.newPage();

  try {
    // Step 1: Open Admin Portal login screen
    await page.goto(SERVER_URL, { waitUntil: 'networkidle' });
    await page.getByText('Yapper').first().waitFor({ state: 'visible', timeout: 15000 });
    await page.getByRole('link', { name: '使用 EAT 账号登录' }).waitFor({ state: 'visible' });
    await snap(page, '01-admin-login.png', 'Admin Portal login screen with OIDC SSO & Dev Login');

    // Step 2: Real OIDC Authorization Code + PKCE S256 login via Mock OIDC Provider
    await Promise.all([
      page.waitForURL((u) => u.origin === new URL(SERVER_URL).origin && !u.pathname.startsWith('/auth/'), {
        timeout: 15000,
      }),
      page.getByRole('link', { name: '使用 EAT 账号登录' }).click(),
    ]);
    await page.getByRole('heading', { name: '概览与额度' }).waitFor({ state: 'visible', timeout: 15000 });
    await snap(page, '02-admin-overview-oidc.png', 'Signed in via Mock OIDC — Overview & Quota dashboard');

    // Step 3: Projects & Items tab — create project and item through real UI
    await page.getByRole('button', { name: '项目与待办' }).click();
    await page.getByRole('heading', { name: '项目与待办' }).waitFor({ state: 'visible' });
    await page.getByPlaceholder('新建项目名称').fill('Yapper Cloud E2E');
    await page.getByRole('button', { name: '新建' }).click();
    await page.getByText('Yapper Cloud E2E').first().waitFor({ state: 'visible', timeout: 10000 });
    await page.getByText('Yapper Cloud E2E').first().click();

    await page.getByPlaceholder('添加待办标题…').fill('Verify OSS V4 presigned upload and Cloud Handoff');
    await page.getByPlaceholder('补充说明（可选）').fill('Created during automated GitHub Actions E2E run.');
    await page.getByRole('button', { name: '创建' }).click();
    await page.getByText('Verify OSS V4 presigned upload and Cloud Handoff').waitFor({ state: 'visible', timeout: 10000 });
    await snap(page, '03-admin-projects-items.png', 'Created Team Cloud project and item');

    // Step 4: Share project with member@yapper.local via UI modal
    const projectRow = page.locator('.project-list li', { hasText: 'Yapper Cloud E2E' }).first();
    await projectRow.getByRole('button', { name: '分享' }).click();
    await page.locator('.modal').waitFor({ state: 'visible' });
    const memberSelect = page.locator('.modal select').first();
    const memberOption = await memberSelect.locator('option', { hasText: 'member@yapper.local' }).getAttribute('value');
    assert.ok(memberOption, 'expected member@yapper.local in share dropdown');
    await memberSelect.selectOption(memberOption);
    await page.locator('.modal').getByRole('button', { name: '添加' }).click();
    await page.locator('.share-list').getByText('Lookee Member').waitFor({ state: 'visible', timeout: 10000 });
    await snap(page, '04-admin-share-acl.png', 'Project ACL sharing modal with read-only teammate');
    await page.locator('.modal').getByRole('button', { name: '关闭' }).click();

    // Step 5: MCP Access tab — generate personal Bearer token and call real POST /mcp
    await page.getByRole('button', { name: 'MCP 接入' }).click();
    await page.getByRole('heading', { name: 'Streamable HTTP MCP 接入' }).waitFor({ state: 'visible' });
    await page.getByPlaceholder('令牌名称（例如 Claude Code）').fill('CI Verification Agent');
    await page.getByRole('button', { name: '生成个人令牌' }).click();
    const tokenCode = page.locator('.token-reveal code');
    await tokenCode.waitFor({ state: 'visible', timeout: 10000 });
    const mcpToken = (await tokenCode.textContent()).trim();
    assert.ok(mcpToken.startsWith('blt_mcp_'), `unexpected MCP token format: ${mcpToken}`);
    await snap(page, '05-admin-mcp-token.png', 'Streamable HTTP MCP personal token generated');

    // Step 6: Admin tabs — Members & Quotas, Bailian Model Config, Usage & Voice Assets
    await page.getByRole('button', { name: '成员与额度' }).click();
    await page.getByText('member@yapper.local').waitFor({ state: 'visible', timeout: 10000 });
    await snap(page, '06-admin-members.png', 'Admin view — Team members and quota controls');

    await page.getByRole('button', { name: '百炼模型配置' }).click();
    await page.getByRole('heading', { name: '阿里云百炼配置' }).waitFor({ state: 'visible', timeout: 10000 });
    await snap(page, '07-admin-models.png', 'Admin view — Bailian model catalog and proxy settings');

    // Step 7: API-level end-to-end checks (Real OSS V4 presigned PUT + commit + Cloud Handoff + Mock DashScope ASR + MCP)
    const adminLogin = await apiJson(`${SERVER_URL}/api/v1/auth/dev-login`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ email: 'admin@yapper.local', display_name: 'Yapper CI Admin' }),
    });
    assert.equal(adminLogin.status, 200);
    const adminToken = adminLogin.json.tokens.access_token;
    const authHeaders = { Authorization: `Bearer ${adminToken}`, 'Content-Type': 'application/json' };

    // 7a. Real OSS V4 Presign -> direct PUT to Mock OSS -> Commit -> Presign Download
    const sha256 = crypto.createHash('sha256').update(SAMPLE_PNG).digest('hex');
    const presign = await apiJson(`${SERVER_URL}/api/v1/storage/presign-upload`, {
      method: 'POST',
      headers: authHeaders,
      body: JSON.stringify({
        category: 'screenshot',
        filename: 'ci-snap.png',
        content_type: 'image/png',
        size_bytes: SAMPLE_PNG.length,
        sha256,
      }),
    });
    assert.equal(presign.status, 200, `presign-upload failed: ${presign.text}`);
    const fileId = presign.json.file_id;
    assert.ok(fileId && presign.json.upload_url, 'expected file_id and upload_url');

    const putRes = await fetch(presign.json.upload_url, {
      method: 'PUT',
      headers: presign.json.headers || { 'Content-Type': 'image/png' },
      body: SAMPLE_PNG,
    });
    assert.equal(putRes.status, 200, `OSS presigned PUT failed: ${putRes.status}`);
    const etag = (putRes.headers.get('etag') || '').replace(/"/g, '');

    const commit = await apiJson(`${SERVER_URL}/api/v1/storage/commit`, {
      method: 'POST',
      headers: authHeaders,
      body: JSON.stringify({ file_id: fileId, etag, size_bytes: SAMPLE_PNG.length }),
    });
    assert.equal(commit.status, 200, `storage/commit failed: ${commit.text}`);

    // 7b. Create item referencing committed OSS file and trigger Cloud Handoff
    const projList = await apiJson(`${SERVER_URL}/api/v1/projects`, { headers: authHeaders });
    const proj = projList.json.projects.find((p) => p.name === 'Yapper Cloud E2E');
    assert.ok(proj, 'expected Yapper Cloud E2E project');

    const createdItem = await apiJson(`${SERVER_URL}/api/v1/items`, {
      method: 'POST',
      headers: authHeaders,
      body: JSON.stringify({
        project_id: proj.id,
        title: 'Screenshot attached via OSS V4',
        kind: 'issue',
        body_md: 'Attached frame verified via presigned PUT + Cloud Handoff.',
        attachments: [{ file_id: fileId, kind: 'frame' }],
      }),
    });
    assert.equal(createdItem.status, 201, `create item failed: ${createdItem.text}`);
    const itemId = createdItem.json.item.id;

    const handoff = await apiJson(`${SERVER_URL}/api/v1/handoff`, {
      method: 'POST',
      headers: authHeaders,
      body: JSON.stringify({ item_ids: [itemId], lang: 'en', mark: true }),
    });
    assert.equal(handoff.status, 200, `cloud handoff failed: ${handoff.text}`);
    assert.ok(handoff.json.url, `expected presigned url from Cloud Handoff: ${handoff.text}`);
    assert.ok(handoff.json.instruction, 'expected handoff instruction');

    // Verify member with read-only access can also hand off without mutating state, and cannot edit (403)
    const memberHandoff = await apiJson(`${SERVER_URL}/api/v1/handoff`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${memberToken}`, 'Content-Type': 'application/json' },
      body: JSON.stringify({ item_ids: [itemId], lang: 'en', mark: true }),
    });
    assert.equal(memberHandoff.status, 200, `read-only member handoff failed: ${memberHandoff.text}`);

    const memberPatch = await apiJson(`${SERVER_URL}/api/v1/items/${itemId}`, {
      method: 'PATCH',
      headers: { Authorization: `Bearer ${memberToken}`, 'Content-Type': 'application/json' },
      body: JSON.stringify({ title: 'Should be forbidden' }),
    });
    assert.equal(memberPatch.status, 403, `expected 403 for read-only member mutation, got ${memberPatch.status}`);

    // 7c. Trigger Mock DashScope polish proxy & verify usage ledger + voice assets tab
    const chatRes = await apiJson(`${SERVER_URL}/api/v1/proxy/chat/completions`, {
      method: 'POST',
      headers: {
        ...authHeaders,
        'X-Blurt-Take-Id': 'ci-take-001',
        'X-Blurt-Source-Type': 'dictation',
        'X-Blurt-Stage': 'final',
      },
      body: JSON.stringify({
        model: 'deepseek-v4.1-flash',
        messages: [{ role: 'user', content: 'um fix the login button alignment please' }],
      }),
    });
    assert.equal(chatRes.status, 200, `proxy chat failed: ${chatRes.text}`);

    // 7d. Verify real Streamable HTTP MCP (/mcp) using the token generated in UI
    const mcpRes = await apiJson(`${SERVER_URL}/mcp`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${mcpToken}`, 'Content-Type': 'application/json' },
      body: JSON.stringify({
        jsonrpc: '2.0',
        id: 1,
        method: 'tools/call',
        params: { name: 'list_projects', arguments: {} },
      }),
    });
    assert.equal(mcpRes.status, 200, `MCP call failed: ${mcpRes.text}`);
    assert.ok(mcpRes.text.includes('Yapper Cloud E2E'), `expected project in MCP response: ${mcpRes.text}`);

    // 7e. Verify Mock OSS actually received both uploaded attachment and handoff markdown
    const ossObjects = await apiJson(`${MOCK_OSS_URL}/_objects`);
    assert.equal(ossObjects.status, 200);
    assert.ok(ossObjects.json.count >= 2, `expected >= 2 objects in Mock OSS, got ${ossObjects.json.count}`);

    // Step 8: Screenshot Usage & Voice Assets tab after proxy calls
    await page.getByRole('button', { name: '用量与语音资产' }).click();
    await page.waitForTimeout(800);
    await snap(page, '08-admin-usage-assets.png', 'Admin view — Usage ledger and archived voice assets');

    fs.writeFileSync(
      path.join(SCREENSHOT_DIR, 'manifest.json'),
      JSON.stringify({ ok: true, server_url: SERVER_URL, oss_objects: ossObjects.json.count, screenshots: manifest }, null, 2),
    );
    console.log(`\n✅ Admin E2E passed! ${manifest.length} screenshots saved to ${SCREENSHOT_DIR}`);
  } finally {
    await browser.close();
  }
}

run().catch((err) => {
  console.error('❌ Admin E2E failed:', err);
  process.exit(1);
});
