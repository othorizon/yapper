import { useEffect, useState } from 'react';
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
  const [serverUrl, setServerUrl] = useState(initialUrl || ENV_DEFAULT_SERVER_URL || 'http://localhost:8080');
  const [providers, setProviders] = useState<TeamProviders | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [devEmail, setDevEmail] = useState('');
  const [devName, setDevName] = useState('');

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
      setError(e instanceof Error ? e.message : String(e));
    } finally {
      setBusy(false);
    }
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
    <div className="team-login-gate">
      <div className="team-login-card">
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
          />
        </label>

        {error && <div className="team-error">{error}</div>}

        <button className="team-btn-primary" disabled={busy || !serverUrl.trim()} onClick={() => void signInOIDC()}>
          {busy ? t('team.login.waiting') : t('team.login.oidc_button')}
        </button>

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
