// Settings → Storage (the Mac's PrivacyStoragePanes.swift StoragePane): everything big that Blurt keeps. The lead is
// the total ("Blurt uses 3.9 GB"); then Recordings (all recordings and snaps; inside them the videos of organized
// recordings, which can go — by age, or all — and "Delete videos automatically"), Models (one row per model folder,
// what it is used for) and App data (dictation's history and audio, the index and build files as one Caches row, job
// logs, hand-off notes, prompts, benchmark samples, temporary files, logs). Every row: an icon, a name, one plain line,
// the size in one size column; what can be done with it (Show in File Explorer, Delete) is in its ⋯ menu and its
// right-click menu. Deleting goes to the Recycle Bin (Windows' own undo, where the Mac's island offers Undo); turning
// automatic deletion on asks first when it would delete something right away. Sizes come from housekeeping.rs
// (`storage_scan`); which model is which from `transcribe.py models` / `dictation-models`. Location leads the page:
// where the data is, Change… (a folder, checked, then a confirm with the size; the data is copied and Blurt restarts)
// and moving back to the user folder (location.rs).
import { useCallback, useEffect, useState } from 'react';
import { Icon, type IconName } from '@blurt/icons';
import { api, onStorageMove, type AppStatus, type LocationCheck, type MoveProgress, type Settings, type StorageLocation, type StorageScan } from '../api';
import { i18n, plural, t } from '../i18n';
import { Group, Line, Page, Popup, Row, S, Switch, Toggle } from '../settings/kit';
import { teamApi, type TeamSessionStatus, type TeamSyncSnapshot } from '../team';
import { revealLabel } from '../reveal';

/** "412 MB", "1.6 GB" — one formatter for every row (the Mac's ByteCountFormatter, file style). */
export function size(bytes: number): string {
  const units = ['KB', 'MB', 'GB', 'TB'];
  let v = Math.max(0, bytes) / 1000;
  let u = 0;
  while (v >= 1000 && u < units.length - 1) {
    v /= 1000;
    u++;
  }
  return `${i18n().formatNumber(v, { maximumFractionDigits: v >= 100 || u === 0 ? 0 : 1 })} ${units[u]}`;
}
const P = (key: string, n: number) => i18n().plural(`st.win.n.${key}`, n);
const CHOICES = [30, 90, 180];

type Action = { label: string; run: () => void; disabled?: boolean; sep?: boolean };

function Menu({ actions, label }: { actions: Action[]; label: string }) {
  const [open, setOpen] = useState<{ x: number; y: number } | null>(null);
  useEffect(() => {
    if (!open) return;
    const c = () => setOpen(null);
    setTimeout(() => window.addEventListener('mousedown', c), 0);
    const k = (e: KeyboardEvent) => e.key === 'Escape' && c();
    window.addEventListener('keydown', k);
    return () => {
      window.removeEventListener('mousedown', c);
      window.removeEventListener('keydown', k);
    };
  }, [open]);
  if (!actions.length) return <span className="st-more-slot" />;
  return (
    <span className="st-more-slot">
      <button className="link st-more" aria-label={`${S('settings.storage.more')}: ${label}`} onClick={(e) => setOpen({ x: e.clientX, y: e.clientY })}><Icon name="more" size={14} /></button>
      {open && (
        <div className="st-menu" role="menu" style={{ left: Math.min(open.x, window.innerWidth - 260), top: open.y }} onMouseDown={(e) => e.stopPropagation()}>
          {actions.map((a, i) => [
            a.sep ? <div key={`s${i}`} className="st-menu-sep" /> : null,
            <button key={i} role="menuitem" disabled={a.disabled} onClick={() => (setOpen(null), a.run())}>{a.label}</button>,
          ])}
        </div>
      )}
    </span>
  );
}

function StorageRow({ icon, title, detail, bytes, tip, actions = [] }: { icon: IconName; title: string; detail?: string; bytes: number; tip?: string; actions?: Action[] }) {
  return (
    <div className="st-row st-storage" title={tip}>
      <span className="st-icon"><Icon name={icon} size={16} /></span>
      <div className="st-text">
        <div className="st-row-title"><span>{title}</span></div>
        {detail && <div className="st-detail">{detail}</div>}
      </div>
      <div className="st-ctl">
        <Menu actions={actions} label={title} />
        <span className="st-size">{size(bytes)}</span>
      </div>
    </div>
  );
}

const FILES: Record<string, { title: string; detail: string; icon: IconName }> = {
  dictation_history: { title: 'settings.storage.dictation_history', detail: 'settings.storage.managed_in_dictation', icon: 'character-cursor' },
  dictation_audio: { title: 'settings.storage.dictation_audio', detail: 'settings.storage.managed_in_dictation', icon: 'waveform' },
  runs: { title: 'settings.privacy.agent_runs', detail: 'settings.storage.detail.runs', icon: 'send' },
  jobs: { title: 'settings.storage.jobs', detail: 'settings.storage.detail.jobs', icon: 'list-box' },
  handoff: { title: 'settings.storage.handoff', detail: 'settings.storage.detail.handoff', icon: 'document' },
  prompts: { title: 'settings.privacy.prompts', detail: 'settings.storage.detail.prompts', icon: 'quote' },
  bench: { title: 'settings.privacy.benchmark_samples', detail: 'settings.storage.detail.bench', icon: 'waveform' },
  tmp: { title: 'settings.storage.tmp', detail: 'settings.storage.detail.tmp', icon: 'inbox' },
  logs: { title: 'win.storage.logs', detail: 'win.storage.logs.detail', icon: 'document' },
  python: { title: 'win.storage.python', detail: 'win.storage.python.detail', icon: 'code' },
  uv_cache: { title: 'win.storage.uv_cache', detail: 'win.storage.uv_cache.detail', icon: 'sync' },
  hf_cache: { title: 'win.storage.hf_cache', detail: 'win.storage.hf_cache.detail', icon: 'waveform' },
};

/** Why the data can't go there, in words (location.rs `check`). */
export function locationError(c: LocationCheck): string {
  const e = c.error ?? 'copy_failed';
  if (e === 'env') return S('win.storage.location.env', c.var ?? 'BLURT_HOME');
  if (e === 'no_space') return S('win.storage.location.error.no_space', size(c.bytes ?? 0), size(c.free ?? 0));
  return S(`win.storage.location.error.${e}`, c.detail ?? '');
}

/** Storage → Location: the data folder, Change…, and back to the user folder. */
export function LocationGroup({ onToast }: { onToast: (m: string) => void }) {
  const [loc, setLoc] = useState<StorageLocation | null>(null);
  // the confirm: where to (null = the user folder) and what the check said
  const [ask, setAsk] = useState<{ to: string | null; check: LocationCheck } | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [moving, setMoving] = useState<MoveProgress | null>(null);
  useEffect(() => {
    api.storageLocation().then(setLoc, (e) => onToast(String(e)));
    return onStorageMove((p) => {
      if (p.phase === 'error') {
        setMoving(null);
        setErr(S('win.storage.location.error.copy_failed', p.detail ?? ''));
      } else setMoving(p);
    });
  }, [onToast]);
  if (!loc) return null;
  const fixed = !!loc.fixed_by;
  const busy = !!moving || loc.moving;
  const checked = (to: string | null, c: LocationCheck) => {
    if (c.cancel) return;
    if (c.ok) return setAsk({ to, check: c });
    setErr(locationError(c));
  };
  const change = async () => {
    setErr(null);
    setAsk(null);
    try {
      const c = await api.storageLocationPick(S('win.storage.location.pick'));
      checked(c.folder ?? null, c);
    } catch (e) {
      onToast(String(e));
    }
  };
  const back = async () => {
    setErr(null);
    checked(null, await api.storageLocationCheck(null));
  };
  const move = async () => {
    if (!ask) return;
    const { to, check } = ask;
    setAsk(null);
    setMoving({ phase: 'copy', done: 0, total: check.bytes ?? 0 });
    const r = await api.storageLocationMove(to).catch((e) => ({ ok: false, error: 'copy_failed', detail: String(e) }) as LocationCheck);
    if (!r.ok) {
      setMoving(null);
      setErr(locationError(r));
    }
  };

  const where = fixed ? `${loc.home} · ${S('win.storage.location.env', loc.fixed_by!)}` : loc.custom && loc.folder ? loc.folder : S('win.storage.location.default', loc.profile);
  let detail: string = where;
  if (moving?.phase === 'copy') detail = S('win.storage.location.copying', size(moving.done), size(moving.total));
  else if (moving?.phase === 'restart') detail = S('win.storage.location.restarting');
  else if (ask) detail = [S('win.storage.location.confirm', size(ask.check.bytes ?? 0), ask.to ?? loc.profile), ask.check.redownload ? S('win.storage.location.redownload') : ''].filter(Boolean).join(' ');
  else if (err) detail = err;
  else if (loc.cleanup) detail = `${where} · ${S('win.storage.location.cleanup')}`;
  return (
    <Group id="storage.location">
      <Row id="storage.location" icon="drive" detail={detail} warn={!!err && !ask && !moving} help={null}>
        {ask ? (
          <>
            <button onClick={() => setAsk(null)}>{S('action.cancel')}</button>
            <button className="primary" onClick={move}>{S('win.storage.location.move')}</button>
          </>
        ) : (
          <>
            <Menu label={S('win.storage.location')} actions={[
              { label: revealLabel(), run: () => api.reveal(loc.custom && loc.folder ? loc.folder : loc.home).catch((e) => onToast(String(e))) },
              ...(loc.custom && !fixed ? [{ label: S('win.storage.location.reset'), run: back, disabled: busy, sep: true }] : []),
            ]} />
            <button disabled={fixed || busy} onClick={change}>{S('win.storage.location.change')}</button>
          </>
        )}
      </Row>
    </Group>
  );
}

export function StoragePane({
  status,
  s,
  save,
  onToast,
  teamSession,
  teamSync,
}: {
  status: AppStatus;
  s: Settings;
  save: (patch: Record<string, unknown>) => Promise<void>;
  onToast: (m: string) => void;
  teamSession?: TeamSessionStatus | null;
  teamSync?: TeamSyncSnapshot;
}) {
  const [scan, setScan] = useState<StorageScan | null>(null);
  const [ossStatus, setOssStatus] = useState<Record<string, unknown> | null>(null);
  const [syncing, setSyncing] = useState(false);
  const [syncError, setSyncError] = useState<string | null>(null);
  const [ask, setAsk] = useState<number | null>(null);
  const load = useCallback(() => api.storageScan().then(setScan, (e) => onToast(String(e))), [onToast]);
  const loadOss = useCallback(() => teamApi.ossStatus().then(setOssStatus, () => {}), []);
  useEffect(() => {
    load();
    loadOss();
  }, [load, loadOss]);

  async function runCloudSync() {
    if (syncing) return;
    setSyncing(true);
    setSyncError(null);
    try {
      await Promise.all([teamApi.syncNow(), teamApi.ossSyncNow(false).catch(() => ({}))]);
      await loadOss();
      onToast(t('team.storage.synced'));
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      setSyncError(msg);
      onToast(msg);
    } finally {
      setSyncing(false);
    }
  }
  const cfg = s.config ?? {};
  const reveal = (p: string) => api.reveal(p).catch((e) => onToast(String(e)));
  const trash = async (paths: string[], name: string) => {
    try {
      await api.storageTrash(paths);
      onToast(S('settings.storage.trashed', name));
    } catch (e) {
      onToast(String(e));
    }
    load();
  };
  const older = (d: number | null) => (scan?.videos ?? []).filter((v) => d == null || v.age_days >= d);
  const bytesOf = (l: { bytes: number }[]) => l.reduce((a, b) => a + b.bytes, 0);
  const trashVideos = async (d: number | null) => {
    const r = await api.videosTrash(d);
    onToast(S('settings.storage.videos.trashed', P('videos', r.count), size(r.bytes)));
    load();
  };
  const setAuto = async (d: number) => {
    if (d && older(d).length && ask !== d) return setAsk(d);
    setAsk(null);
    await api.videosAutoSet(d || null);
    load();
  };

  const recBytes = bytesOf(scan?.folders ?? []);
  const sessions = (scan?.folders ?? []).reduce((a, f) => a + f.sessions, 0);
  const files = scan?.files ?? [];
  const caches = files.filter((f) => f.key === 'index' || f.key === 'build');
  const others = files.filter((f) => f.key !== 'index' && f.key !== 'build');
  const total = recBytes + bytesOf(files);
  const ossFiles = typeof ossStatus?.synced_files === 'number' ? ossStatus.synced_files : 0;
  const syncedFilesCount = Math.max(ossFiles, teamSync?.uploadedFileCount ?? 0);
  const cloudConnected = !!teamSession?.signed_in;
  const cloudDetail = syncError
    ? syncError
    : cloudConnected
      ? plural('settings.storage.cloud.connected', syncedFilesCount)
      : t('settings.storage.cloud.disconnected');

  return (
    <Page id="storage" lead={scan ? (
      <span className="st-lead-split">
        <span>{S('settings.storage.uses', size(total))}</span>
        {typeof scan.available === 'number' && <span className="st-dim st-num">{S('settings.storage.available', size(scan.available))}</span>}
      </span>
    ) : S('settings.storage.counting')}>
      <Group id="storage.cloud" title={t('team.account.storage')} footer={t('team.archival.notice')}>
        <Row
          id="storage.cloud"
          icon="cloud"
          title={t('team.account.storage')}
          detail={cloudDetail}
          warn={!!syncError || !cloudConnected}
        >
          <button
            disabled={syncing || !cloudConnected}
            onClick={() => void runCloudSync()}
            data-testid="storage-cloud-sync-now"
          >
            {syncing ? t('team.storage.syncing') : t('team.storage.sync_now')}
          </button>
        </Row>
        <Toggle
          id="storage.cloud_archive_video"
          on={((s as Record<string, any>).storage?.oss?.archive_original_video ?? true) !== false}
          set={(v) => {
            const curOss = ((s as Record<string, any>).storage?.oss ?? {}) as Record<string, unknown>;
            void save({ storage: { oss: { ...curOss, archive_original_video: v } } });
          }}
        />
      </Group>
      <LocationGroup onToast={onToast} />
      <Group id="storage.recordings" accessory={scan ? <span className="st-size">{size(recBytes)}</span> : undefined}>
        {scan && (
          <StorageRow icon="record" title={S('settings.privacy.recordings_screenshots')} bytes={recBytes}
            detail={sessions ? P('recordings', sessions) + (scan.folders.length > 1 ? ` · ${P('folders', scan.folders.length)}` : '') : S('settings.storage.none_yet')}
            tip={scan.folders.map((f) => f.path).join('\n')}
            actions={scan.folders.map((f) => ({ label: scan.folders.length > 1 ? `${revealLabel()} · ${f.path.split(/[\\/]/).slice(-3, -1).join('/')}` : revealLabel(), run: () => reveal(f.path) }))} />
        )}
        {scan && scan.videos.length > 0 && (
          <StorageRow icon="film" title={S('settings.storage.videos')} bytes={bytesOf(scan.videos)} tip={S('settings.storage.videos.footer')}
            detail={S('settings.storage.videos.detail', P('videos', scan.videos.length))}
            actions={[
              ...CHOICES.map((d, i) => ({ label: `${S('settings.privacy.move_trash')} · ${S('settings.storage.videos.older', d)}${older(d).length ? ` (${size(bytesOf(older(d)))})` : ''}`, disabled: !older(d).length, run: () => trashVideos(d), sep: i === 0 && false })),
              { label: `${S('settings.privacy.move_trash')} · ${S('settings.storage.videos.all')} (${size(bytesOf(scan.videos))})`, run: () => trashVideos(null), sep: true },
            ]} />
        )}
        <Row id="storage.auto_delete" icon="history" detail={ask ? `${S('settings.storage.videos.auto_confirm')} ${P('videos', older(ask).length)} (${size(bytesOf(older(ask)))}). ${S('settings.storage.videos.confirm')}` : undefined} warn={!!ask}>
          {ask ? (
            <>
              <button onClick={() => setAsk(null)}>{S('action.cancel')}</button>
              <button className="danger" onClick={() => setAuto(ask)}>{S('settings.storage.videos.auto_on')}</button>
            </>
          ) : (
            <Popup label={S('settings.storage.videos.auto')} value={scan?.auto_days ?? 0} dividers={[1]}
              choices={[[0, S('settings.storage.videos.never')], ...CHOICES.map((d) => [d, S('settings.storage.videos.after', d)] as [number, string])]} onChange={setAuto} />
          )}
        </Row>
      </Group>

      <Group id="storage.files" accessory={scan ? <span className="st-size">{size(bytesOf(files))}</span> : undefined}>
        {others.slice(0, 1).map((f) => fileRow(f))}
        {caches.length > 0 && (
          <StorageRow icon="sync" title={S('settings.storage.caches')} detail={S('settings.storage.rebuilt')} bytes={bytesOf(caches)} tip={caches.map((c) => c.path).join('\n')}
            actions={[
              { label: revealLabel(), run: () => reveal(caches[caches.length - 1].path) },
              ...caches.filter((c) => c.removable).map((c) => ({ label: S('settings.privacy.move_trash'), run: () => trash([c.path], S('settings.storage.caches')), sep: true })),
            ]} />
        )}
        {others.slice(1).map((f) => fileRow(f))}
        {/* paths, not sizes: each its own glyph, its action behind the same ⋯ as every other row (sizes are the only
            text at the trailing edge) */}
        {([['win.storage.config', s.config_path, 'sliders'], ['win.storage.scripts', status.scripts, 'code'], ['win.storage.uv', status.uv, 'terminal']] as [string, string | null | undefined, IconName][]).map(([k, p, ic]) => (
          <Line key={k} icon={ic} title={S(k)} detail={p ?? S('win.storage.missing')} warn={!p}>
            <Menu actions={p ? [{ label: revealLabel(), run: () => reveal(p) }] : []} label={S(k)} />
          </Line>
        ))}
        {status.os === 'linux' && (
          <Line title={S('win.storage.dmabuf')} detail={S('win.storage.restart')}>
            <Switch on={!!cfg.app?.disable_dmabuf} label={S('win.storage.dmabuf')} set={(v) => save({ app: { ...(cfg.app ?? {}), disable_dmabuf: v } })} />
          </Line>
        )}
      </Group>
    </Page>
  );

  function fileRow(f: StorageScan['files'][number]) {
    const meta = FILES[f.key] ?? { title: f.key, detail: '', icon: 'document' as IconName };
    return (
      <StorageRow key={f.key} icon={meta.icon} title={S(meta.title)} detail={meta.detail ? S(meta.detail) : undefined} bytes={f.bytes} tip={f.path}
        actions={[{ label: revealLabel(), run: () => reveal(f.path) }, ...(f.removable ? [{ label: S('settings.privacy.move_trash'), run: () => trash([f.path], S(meta.title)), sep: true }] : [])]} />
    );
  }
}
