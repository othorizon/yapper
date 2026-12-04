import { useEffect, useRef, useState } from 'react';
import { api } from '../api';
import { t } from '../i18n';
import { teamApi, type TeamProviders, type TeamSessionStatus } from '../team';

const ENV_DEFAULT_SERVER_URL = (
  (import.meta as unknown as { env?: Record<string, string | undefined> }).env?.VITE_YAPPER_SERVER_URL ?? ''
)
  .trim()
  .replace(/\/+$/, '');

export function TeamLoginGate({
  initialUrl,
  onSignedIn,
}: {
  initialUrl: string;
  onSignedIn: (st: TeamSessionStatus) => void;
}) {
  const [serverUrl, setServerUrl] = useState(initialUrl || ENV_DEFAULT_SERVER_URL || '');
  const [providers, setProviders] = useState<TeamProviders | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [devEmail, setDevEmail] = useState('');
  const [devName, setDevName] = useState('');
  const cardRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const el = cardRef.current;
    if (!el) return;
    const syncSize = () => {
      const h = Math.ceil(el.getBoundingClientRect().height + 48);
      void api.loginWindow(true, h).catch(() => {});
    };
    syncSize();
    if (typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver(syncSize);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);

  useEffect(() => {
    if (initialUrl && !serverUrl) setServerUrl(initialUrl);
  }, [initialUrl, serverUrl]);

  useEffect(() => {
    const clean = serverUrl.trim();
    if (!clean.startsWith('http://') && !clean.startsWith('https://')) return;
    let alive = true;
    const h = setTimeout(() => {
      teamApi.providers(clean).then(
        (p) => alive && setProviders(p),
        () => alive && setProviders(null),
      );
    }, 300);
    return () => {
      alive = false;
      clearTimeout(h);
    };
  }, [serverUrl]);

  async function signInOIDC() {
    setBusy(true);
    setError('');
    try {
      const st = await teamApi.loginOIDC(serverUrl.trim());
      onSignedIn(st);
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      if (!/cancel/i.test(msg)) setError(msg);
    } finally {
      setBusy(false);
    }
  }

  async function cancelOIDC() {
    await teamApi.cancelLogin().catch(() => {});
    setBusy(false);
  }

  async function signInDev(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError('');
    try {
      const st = await teamApi.loginDev(serverUrl.trim(), devEmail.trim(), devName.trim() || undefined);
      onSignedIn(st);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="team-login-gate" data-testid="team-login-gate">
      <div className="team-login-card" ref={cardRef}>
        <div className="team-login-brand">
          <img src="/yapper-logo.png" alt="Yapper" width={48} height={48} style={{ borderRadius: 12 }} />
          <div>
            <h1>Yapper</h1>
            <p className="team-login-slogan">{t('team.slogan')}</p>
          </div>
        </div>
        <h2>{t('team.login.title')}</h2>
        <p className="team-login-sub">{t('team.login.subtitle')}</p>

        <label className="team-field">
          <span>{t('team.server_url')}</span>
          <input
            type="url"
            value={serverUrl}
            onChange={(e) => setServerUrl(e.target.value)}
            placeholder="https://yapper.company.com"
            disabled={busy}
            data-testid="team-server-url"
          />
        </label>

        {error && <div className="team-error">{error}</div>}

        <div className="team-login-actions">
          <button
            className="primary team-btn-primary"
            disabled={busy || !serverUrl.trim()}
            onClick={() => void signInOIDC()}
            data-testid="team-oidc-login"
          >
            {busy ? t('team.login.waiting') : t('team.login.oidc_button')}
          </button>
          {busy && (
            <button
              className="team-btn-secondary"
              type="button"
              onClick={() => void cancelOIDC()}
              data-testid="team-oidc-cancel"
            >
              {t('action.cancel')}
            </button>
          )}
        </div>

        {providers?.dev_local_auth && (
          <form className="team-dev-form" onSubmit={(e) => void signInDev(e)}>
            <div className="team-divider">{t('team.login.dev_title')}</div>
            <input
              type="email"
              required
              value={devEmail}
              onChange={(e) => setDevEmail(e.target.value)}
              placeholder={t('team.login.email_placeholder')}
              disabled={busy}
            />
            <input
              type="text"
              value={devName}
              onChange={(e) => setDevName(e.target.value)}
              placeholder={t('team.login.name_placeholder')}
              disabled={busy}
            />
            <button className="team-btn-secondary" type="submit" disabled={busy}>
              {t('team.login.submit')}
            </button>
          </form>
        )}

        <p className="team-archival-note">{t('team.archival.notice')}</p>
      </div>
    </div>
  );
}
