// Settings → Account (App group): signed-in team account, usage quota, and MCP access tokens
// (ports macOS Settings/AccountPane.swift).
import { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../api';
import { i18n, t } from '../i18n';
import { Group, Line, Page, Row } from '../settings/kit';
import { teamApi, type TeamBootstrap, type TeamMCPToken, type TeamSessionStatus } from '../team';

export function AccountPane({
  session,
  onSignedOut,
  onBootstrap,
  onToast,
}: {
  session: TeamSessionStatus | null;
  onSignedOut: () => void;
  onBootstrap: (b: TeamBootstrap) => void;
  onToast: (m: string) => void;
}) {
  const [tokens, setTokens] = useState<TeamMCPToken[]>([]);
  const [endpoint, setEndpoint] = useState('');
  const [loadingTokens, setLoadingTokens] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [creating, setCreating] = useState(false);
  const [freshToken, setFreshToken] = useState<string | null>(null);
  const [freshTokenId, setFreshTokenId] = useState<string | null>(null);
  const [copiedToken, setCopiedToken] = useState(false);
  const [copiedEndpoint, setCopiedEndpoint] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const boot = session?.bootstrap ?? null;
  const serverUrl = (session?.server_url ?? '').replace(/\/+$/, '');
  const mcpEndpoint = endpoint || boot?.mcp?.endpoint || (serverUrl ? `${serverUrl}/mcp` : '/mcp');

  const loadTokens = useCallback(async () => {
    setLoadingTokens(true);
    try {
      const r = await teamApi.mcpTokens();
      setTokens(r.tokens ?? []);
      if (r.mcp_endpoint) setEndpoint(r.mcp_endpoint);
      setError(null);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setLoadingTokens(false);
    }
  }, []);

  const onBootstrapRef = useRef(onBootstrap);
  const onToastRef = useRef(onToast);
  onBootstrapRef.current = onBootstrap;
  onToastRef.current = onToast;

  const refreshQuota = useCallback(async () => {
    setRefreshing(true);
    try {
      const b = await teamApi.bootstrap();
      onBootstrapRef.current(b);
    } catch (e) {
      onToastRef.current(e instanceof Error ? e.message : String(e));
    } finally {
      setRefreshing(false);
    }
  }, []);

  useEffect(() => {
    void refreshQuota();
    void loadTokens();
  }, [refreshQuota, loadTokens]);

  async function createToken() {
    if (creating) return;
    setCreating(true);
    try {
      const res = await teamApi.createMCPToken(navigator.userAgent.includes('Windows') ? 'Windows Agent' : 'Linux Agent');
      setFreshToken(res.token);
      setFreshTokenId(res.token_info.id);
      setCopiedToken(false);
      setError(null);
      await loadTokens();
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setCreating(false);
    }
  }

  async function revokeToken(id: string) {
    try {
      await teamApi.revokeMCPToken(id);
      setTokens((prev) => prev.filter((x) => x.id !== id));
      // Immediately clear the one-time plaintext banner when that token is revoked (Scenario 3).
      if (freshTokenId === id) {
        setFreshToken(null);
        setFreshTokenId(null);
        setCopiedToken(false);
      }
      setError(null);
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e));
    }
  }

  async function signOut() {
    await teamApi.logout().catch(() => {});
    onSignedOut();
  }

  const host = (() => {
    try {
      return serverUrl ? new URL(serverUrl).host : '';
    } catch {
      return serverUrl;
    }
  })();

  const userDetail = boot
    ? [
        boot.user.display_name || boot.user.email,
        boot.user.display_name && boot.user.email ? boot.user.email : null,
        host || null,
      ]
        .filter(Boolean)
        .join(' · ')
    : t('settings.account.user.loading');

  const fmt = (n: number) => i18n().formatNumber(Math.max(0, Math.round(n)));
  const quotaDetail = boot?.quota
    ? `${t('settings.account.quota.tokens', { a: fmt(boot.quota.token_used), b: fmt(boot.quota.token_limit) })} · ${t('settings.account.quota.asr', { a: fmt(boot.quota.asr_seconds_used), b: fmt(boot.quota.asr_seconds_limit) })}`
    : t('settings.account.quota.detail');

  return (
    <Page id="account">
      <Group id="account.profile" title={t('settings.account.section.profile')} footer={t('team.archival.notice')}>
        <Row id="account.user" icon="cloud" title={t('settings.account.user')} detail={userDetail}>
          <button onClick={() => void signOut()} data-testid="account-sign-out">
            {t('team.account.sign_out')}
          </button>
        </Row>
      </Group>

      <Group id="account.usage" title={t('settings.account.section.usage')}>
        <Row id="account.quota" icon="progress" title={t('settings.account.quota')} detail={quotaDetail}>
          <button disabled={refreshing} onClick={() => void refreshQuota()} data-testid="account-quota-refresh">
            {refreshing ? t('team.storage.syncing') : t('settings.account.refresh')}
          </button>
        </Row>
      </Group>

      <Group id="account.mcp" title={t('settings.account.section.mcp')} footer={t('settings.account.mcp.detail')}>
        <Line icon="globe" title={t('settings.account.mcp.endpoint')} detail={mcpEndpoint}>
          <button
            onClick={() => {
              void api.copyText(mcpEndpoint);
              setCopiedEndpoint(true);
            }}
            data-testid="account-copy-endpoint"
          >
            {copiedEndpoint ? t('settings.account.copied') : t('settings.account.copy')}
          </button>
        </Line>

        {freshToken && (
          <div className="st-account-fresh" data-testid="mcp-fresh-token-banner">
            <div className="st-account-fresh-head">
              <span>{t('settings.account.mcp.new_token_notice')}</span>
              <button
                onClick={() => {
                  void api.copyText(freshToken);
                  setCopiedToken(true);
                }}
                data-testid="mcp-copy-fresh-token"
              >
                {copiedToken ? t('settings.account.copied') : t('settings.account.copy')}
              </button>
            </div>
            <code className="st-account-fresh-code" data-testid="mcp-fresh-token-value">{freshToken}</code>
          </div>
        )}

        <Line
          icon="mcp"
          title={t('team.mcp.create')}
          detail={loadingTokens ? t('settings.account.mcp.loading') : tokens.length === 0 ? t('settings.account.mcp.empty') : undefined}
        >
          <button className="primary" disabled={creating} onClick={() => void createToken()} data-testid="mcp-create-token">
            {t('team.mcp.create')}
          </button>
        </Line>

        {error && <div className="st-account-err">{error}</div>}

        {tokens.map((tok) => (
          <Line
            key={tok.id}
            icon="code"
            title={tok.name || tok.token_prefix}
            detail={[
              tok.token_prefix,
              tok.created_at ? t('settings.account.mcp.created', { a: tok.created_at.slice(0, 10) }) : null,
              tok.last_used_at ? t('settings.account.mcp.last_used', { a: tok.last_used_at.slice(0, 10) }) : null,
            ]
              .filter(Boolean)
              .join(' · ')}
          >
            <button
              onClick={() => void revokeToken(tok.id)}
              data-testid={`mcp-revoke-${tok.id}`}
            >
              {t('settings.account.mcp.revoke')}
            </button>
          </Line>
        ))}
      </Group>
    </Page>
  );
}
