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

  const browser = await chromium.launch({
    headless: true,
    ...(process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH
      ? { executablePath: process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH }
      : {}),
  });
  // The portal follows the browser's language; these steps find controls by their Chinese names.
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: 'zh-CN' });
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

    // A transient bootstrap failure on reload must not send a signed-in user back to OIDC.
    await page.route('**/api/v1/bootstrap', (route) => route.fulfill({ status: 503, body: '{}' }), { times: 1 });
    await page.reload();
    await page.getByRole('button', { name: '重试', exact: true }).click();
    await page.getByRole('heading', { name: '概览与额度' }).waitFor();

    // Step 3: Projects & Items tab — create project (default private) and item through real UI
    await page.getByRole('button', { name: '项目与事项' }).click();
    await page.getByRole('heading', { name: '项目与事项' }).waitFor({ state: 'visible' });
    await page.getByPlaceholder('新建项目名称').fill('Yapper Cloud E2E');
    await page.getByRole('button', { name: '新建' }).click();
    const projectRow = page.locator('.project-list li', { hasText: 'Yapper Cloud E2E' }).first();
    await projectRow.waitFor({ state: 'visible', timeout: 10000 });
    await projectRow.getByText('私有').waitFor({ state: 'visible', timeout: 5000 });
    await projectRow.click();
    await page.getByRole('heading', { name: '项目笔记' }).waitFor({ state: 'visible', timeout: 10000 });

    await page.getByPlaceholder('事项标题').fill('Verify OSS V4 presigned upload and Cloud Handoff');
    await page.getByPlaceholder('补充说明（可选）').fill('Created during automated GitHub Actions E2E run.');
    await page.getByRole('button', { name: '创建' }).click();
    await page.getByText('Verify OSS V4 presigned upload and Cloud Handoff').waitFor({ state: 'visible', timeout: 10000 });
    await snap(page, '03-admin-projects-items.png', 'Created Team Cloud project and item');

    // Step 4: Project settings modal — widen visibility to invite-only (with confirmation), enable daily report, and share with member@yapper.local
    await projectRow.getByRole('button', { name: '设置' }).click();
    const modal = page.locator('.modal');
    await modal.waitFor({ state: 'visible' });
    assert.equal(await modal.locator('.share-list').count(), 0, 'private project settings should hide member list');

    await modal.locator('label.visibility-choice', { hasText: '邀请制' }).click();
    const confirmBox = modal.locator('.confirm-box');
    await confirmBox.waitFor({ state: 'visible', timeout: 10000 });
    await confirmBox.getByRole('button', { name: '更改' }).click();
    await confirmBox.waitFor({ state: 'hidden', timeout: 10000 });
    await modal.locator('.share-list').waitFor({ state: 'visible', timeout: 10000 });

    const dailyReportToggle = modal
      .locator('label.visibility-choice', { hasText: '项目日报' })
      .locator('input[type="checkbox"]');
    await dailyReportToggle.click();
    await page.waitForFunction(
      () => {
        const el = document.querySelector('.modal input[type="checkbox"]');
        return !!el && el.checked && !el.disabled;
      },
      null,
      { timeout: 10000 },
    );

    const memberSelect = modal.locator('select').first();
    const memberOption = await memberSelect.locator('option', { hasText: 'member@yapper.local' }).getAttribute('value');
    assert.ok(memberOption, 'expected member@yapper.local in share dropdown');
    await memberSelect.selectOption(memberOption);
    await modal.getByRole('button', { name: '添加' }).click();
    await modal.locator('.share-list').getByText('Lookee Member').waitFor({ state: 'visible', timeout: 10000 });
    await snap(page, '04-admin-share-acl.png', 'Project settings modal — invite-only visibility, daily report switch, and read-only teammate ACL');
    await modal.getByRole('button', { name: '关闭' }).click();
    await projectRow.getByText('邀请制').waitFor({ state: 'visible', timeout: 10000 });

    // Step 5: MCP Access tab — generate personal Bearer token and call real POST /mcp
    await page.getByRole('button', { name: 'MCP 访问' }).click();
    await page.getByRole('heading', { name: 'MCP 访问', exact: true }).waitFor({ state: 'visible' });
    await page.getByPlaceholder('令牌名称（例如 Claude Code）').fill('CI Verification Agent');
    await page.getByRole('button', { name: '新建 MCP 令牌' }).click();
    const tokenCode = page.locator('.token-reveal code');
    await tokenCode.waitFor({ state: 'visible', timeout: 10000 });
    const mcpToken = (await tokenCode.textContent()).trim();
    assert.ok(mcpToken.startsWith('blt_mcp_'), `unexpected MCP token format: ${mcpToken}`);
    await snap(page, '05-admin-mcp-token.png', 'Streamable HTTP MCP personal token generated');

    // Step 6: Project Daily Reports & Overview + Admin tabs — Members & Quotas, Bailian Model Config, Team Vocab
    await page.getByRole('button', { name: '日报与全景' }).click();
    await page.getByRole('heading', { name: '项目日报与全景' }).waitFor({ state: 'visible', timeout: 10000 });
    await page.locator('.report-project', { hasText: 'Yapper Cloud E2E' }).waitFor({ state: 'visible', timeout: 10000 });

    await page.getByRole('button', { name: '成员与额度' }).click();
    await page.getByText('member@yapper.local').waitFor({ state: 'visible', timeout: 10000 });
    await snap(page, '06-admin-members.png', 'Admin view — Team members and quota controls');

    await page.getByRole('button', { name: '百炼模型配置' }).click();
    await page.getByRole('heading', { name: '阿里云百炼配置' }).waitFor({ state: 'visible', timeout: 10000 });
    await snap(page, '07-admin-models.png', 'Admin view — Bailian model catalog and proxy settings');

    await page.getByRole('navigation').getByRole('button', { name: '个人词库' }).click();
    await page.getByRole('heading', { name: '个人词库', level: 2 }).waitFor();
    await page.getByRole('heading', { name: '我隐藏的团队词' }).waitFor();
    await page.getByRole('button', { name: '团队词库' }).click();
    await page.getByRole('heading', { name: '团队词库' }).waitFor({ state: 'visible', timeout: 10000 });

    // Step 7: API-level end-to-end checks using the EXACT SAME OIDC-authenticated admin session cookie
    const sessionCookies = await context.cookies();
    const cookieHeader = sessionCookies.map((c) => `${c.name}=${c.value}`).join('; ');
    assert.ok(cookieHeader.length > 0, 'expected OIDC session cookie in browser context');
    const authHeaders = { Cookie: cookieHeader, 'Content-Type': 'application/json' };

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

    // 7b. Verify project-centric settings, create item referencing committed OSS file, and trigger Cloud Handoff
    const projList = await apiJson(`${SERVER_URL}/api/v1/projects`, { headers: authHeaders });
    const proj = projList.json.projects.find((p) => p.name === 'Yapper Cloud E2E');
    assert.ok(proj, 'expected Yapper Cloud E2E project');
    assert.equal(proj.visibility, 'invite_only', `expected invite_only visibility, got ${proj.visibility}`);
    assert.equal(proj.daily_report_enabled, true, 'expected daily_report_enabled to be true');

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

    // 7c. Trigger Mock DashScope polish proxy with project context & verify usage ledger + voice assets tab
    const chatRes = await apiJson(`${SERVER_URL}/api/v1/proxy/chat/completions`, {
      method: 'POST',
      headers: {
        ...authHeaders,
        'X-Blurt-Take-Id': 'ci-take-001',
        'X-Blurt-Source-Type': 'dictation',
        'X-Blurt-Stage': 'final',
        'X-Blurt-Project-Id': proj.id,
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
    assert.ok(mcpRes.text.includes('invite_only'), `expected invite_only visibility in MCP response: ${mcpRes.text}`);

    const mcpNoteRes = await apiJson(`${SERVER_URL}/mcp`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${mcpToken}`, 'Content-Type': 'application/json' },
      body: JSON.stringify({
        jsonrpc: '2.0',
        id: 2,
        method: 'tools/call',
        params: {
          name: 'save_memory_note',
          arguments: {
            scope: 'project',
            project_id: proj.id,
            title: 'E2E Architecture Note',
            content: 'Saved via Streamable HTTP MCP during Admin E2E verification.',
          },
        },
      }),
    });
    assert.equal(mcpNoteRes.status, 200, `MCP save_memory_note failed: ${mcpNoteRes.text}`);
    assert.ok(!mcpNoteRes.json?.result?.isError, `MCP save_memory_note returned error: ${mcpNoteRes.text}`);

    const notesList = await apiJson(`${SERVER_URL}/api/v1/projects/${proj.id}/notes`, { headers: authHeaders });
    assert.equal(notesList.status, 200, `list project notes failed: ${notesList.text}`);
    assert.ok(
      (notesList.json?.notes || []).some((n) => n.title === 'E2E Architecture Note'),
      `expected E2E Architecture Note in project notes: ${notesList.text}`,
    );

    const mcpReportRes = await apiJson(`${SERVER_URL}/mcp`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${mcpToken}`, 'Content-Type': 'application/json' },
      body: JSON.stringify({
        jsonrpc: '2.0',
        id: 3,
        method: 'tools/call',
        params: { name: 'get_project_daily_report', arguments: { project_id: proj.id } },
      }),
    });
    assert.equal(mcpReportRes.status, 200, `MCP get_project_daily_report failed: ${mcpReportRes.text}`);
    assert.ok(!mcpReportRes.json?.result?.isError, `MCP get_project_daily_report returned error: ${mcpReportRes.text}`);

    // 7e. Mock OSS received the uploaded attachment. The handoff note itself is not stored in OSS (since b6b9da61): the
    //     server serves it at GET /h/{token}, its attachments at /h/{token}/f/{fileID}/{name}.
    const ossObjects = await apiJson(`${MOCK_OSS_URL}/_objects`);
    assert.equal(ossObjects.status, 200);
    assert.ok(ossObjects.json.count >= 1, `expected the uploaded attachment in Mock OSS, got ${ossObjects.json.count}`);
    assert.match(handoff.json.url, /\/h\/[^/]+$/, `expected a server short link from Cloud Handoff: ${handoff.json.url}`);
    const handoffNote = await apiJson(handoff.json.url);
    assert.equal(handoffNote.status, 200, `handoff note link failed: ${handoffNote.status} ${handoffNote.text.slice(0, 200)}`);
    assert.ok(handoffNote.text.length > 0, 'expected the handoff note body');

    // Step 8: Verify Admin Console vs Member isolation (ticket #18):
    // Member creates a private project; admin cannot see it on member API or MCP,
    // non-admin gets 403 on /api/v1/admin/projects, and admin sees it in 全部项目.
    const memberPrivProj = await apiJson(`${SERVER_URL}/api/v1/projects`, {
      method: 'POST',
      headers: { Authorization: `Bearer ${memberToken}`, 'Content-Type': 'application/json' },
      body: JSON.stringify({
        name: 'Member Private Secret',
        visibility: 'private',
        daily_report_enabled: true,
      }),
    });
    assert.equal(memberPrivProj.status, 201, `member create private project failed: ${memberPrivProj.text}`);

    const adminMemberProjs = await apiJson(`${SERVER_URL}/api/v1/projects`, { headers: authHeaders });
    assert.ok(
      !(adminMemberProjs.json?.projects || []).some((p) => p.name === 'Member Private Secret'),
      'admin must not see member private project on member /api/v1/projects',
    );
    const memberAdminDenied = await apiJson(`${SERVER_URL}/api/v1/admin/projects`, {
      headers: { Authorization: `Bearer ${memberToken}` },
    });
    assert.equal(memberAdminDenied.status, 403, `expected 403 for member on /api/v1/admin/projects, got ${memberAdminDenied.status}`);
    const adminAllProjs = await apiJson(`${SERVER_URL}/api/v1/admin/projects`, { headers: authHeaders });
    assert.equal(adminAllProjs.status, 200, `admin /api/v1/admin/projects failed: ${adminAllProjs.text}`);
    assert.ok(
      (adminAllProjs.json?.projects || []).some((p) => p.name === 'Member Private Secret'),
      'admin console /api/v1/admin/projects should list member private project',
    );

    await page.getByRole('button', { name: '全部项目' }).click();
    await page.getByRole('heading', { name: '全部项目' }).waitFor({ state: 'visible', timeout: 10000 });
    await page.getByRole('cell', { name: /Member Private Secret/ }).waitFor({ state: 'visible', timeout: 10000 });
    await snap(page, '08-admin-all-projects.png', 'Admin console — All projects (including private) with reports, overview, and notes');

    // Step 9: Screenshot Usage & Voice Assets tab after proxy calls (including project filter)
    await page.getByRole('button', { name: '用量与听写' }).click();
    await page.getByLabel('按项目筛选').waitFor({ state: 'visible', timeout: 10000 });
    await page.waitForTimeout(800);
    await snap(page, '09-admin-usage-assets.png', 'Admin view — Usage ledger and archived voice assets');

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
