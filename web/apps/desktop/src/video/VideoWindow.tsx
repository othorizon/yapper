import { useCallback, useEffect, useRef, useState } from 'react';
import { LogicalSize } from '@tauri-apps/api/dpi';
import { getCurrentWindow } from '@tauri-apps/api/window';
import { applyPlatform, applyTheme } from '@blurt/ui';
import type { OpenVideoRequest } from '@blurt/review/host';
import { api, fileSrc, inTauri, invoke, listen } from '../api';
import { setLang, t } from '../i18n';
import './video-window.css';

function clock(sec: number): string {
  const total = Math.max(0, Math.floor(sec));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const pad = (n: number) => String(n).padStart(2, '0');
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${m}:${pad(s)}`;
}

export default function VideoWindow() {
  const [req, setReq] = useState<OpenVideoRequest | null>(null);
  const [src, setSrc] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [failed, setFailed] = useState(false);
  const [, setLangTick] = useState(0);

  const videoRef = useRef<HTMLVideoElement | null>(null);
  const pendingSeekRef = useRef<number | null>(null);
  const retriesRef = useRef(0);
  const reqIdRef = useRef(0);
  const fittedForReqRef = useRef(0);

  const loadSource = useCallback(async (next: OpenVideoRequest, seekTo?: number | null, forceCloud = false) => {
    const id = ++reqIdRef.current;
    pendingSeekRef.current = seekTo != null && Number.isFinite(seekTo) && seekTo > 0 ? seekTo : null;
    setFailed(false);

    if (!forceCloud && next.path) {
      setSrc(fileSrc(next.path));
      setLoading(false);
      return;
    }
    if (!next.fileId) {
      setSrc(null);
      setLoading(false);
      setFailed(true);
      return;
    }

    setLoading(true);
    try {
      const r = await invoke<{ url?: string }>('team_presign_file', { fileId: next.fileId });
      if (reqIdRef.current !== id) return;
      if (r && typeof r.url === 'string' && r.url) {
        setSrc(r.url);
        setLoading(false);
      } else {
        setSrc(null);
        setLoading(false);
        setFailed(true);
      }
    } catch {
      if (reqIdRef.current !== id) return;
      setSrc(null);
      setLoading(false);
      setFailed(true);
    }
  }, []);

  const applyRequest = useCallback(
    (next: OpenVideoRequest) => {
      retriesRef.current = 0;
      setReq(next);
      const title = next.title?.trim() || t('video.title');
      document.title = title;
      if (inTauri) void getCurrentWindow().setTitle(title).catch(() => {});
      void loadSource(next, next.time ?? null, false);
    },
    [loadSource],
  );

  // Sync platform / theme / locale with app status
  useEffect(() => {
    let alive = true;
    const theme = applyTheme('auto');
    applyPlatform('win');
    api
      .status()
      .then((st) => {
        if (!alive) return;
        setLang(st.lang);
        setLangTick((n) => n + 1);
        applyPlatform(st.platform);
      })
      .catch(() => {});
    return () => {
      alive = false;
      theme.dispose();
    };
  }, []);

  // Load initial request & listen for subsequent openVideo reuse events
  useEffect(() => {
    let alive = true;
    invoke<OpenVideoRequest | null>('video_get')
      .then((initial) => {
        if (alive && initial) applyRequest(initial);
      })
      .catch(() => {
        if (alive) {
          setLoading(false);
          setFailed(true);
        }
      });
    const off = listen<OpenVideoRequest>('video://open', (next) => {
      applyRequest(next);
    });
    return () => {
      alive = false;
      off();
    };
  }, [applyRequest]);

  // F11 toggles native window fullscreen; Escape exits window fullscreen; Ctrl+W closes the window
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'F11' && inTauri) {
        e.preventDefault();
        const w = getCurrentWindow();
        void w.isFullscreen().then((fs) => w.setFullscreen(!fs)).catch(() => {});
      } else if (e.key === 'Escape' && inTauri && !document.fullscreenElement) {
        const w = getCurrentWindow();
        void w.isFullscreen().then((fs) => (fs ? w.setFullscreen(false) : undefined)).catch(() => {});
      } else if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'w' && inTauri) {
        e.preventDefault();
        void getCurrentWindow().close().catch(() => {});
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  const handleLoadedMetadata = () => {
    const v = videoRef.current;
    if (!v) return;
    if (pendingSeekRef.current != null && pendingSeekRef.current > 0) {
      v.currentTime = pendingSeekRef.current;
      pendingSeekRef.current = null;
    }
    void v.play().catch(() => {});

    // Fit window to video aspect ratio once per opened request when not in fullscreen
    if (inTauri && fittedForReqRef.current !== reqIdRef.current && v.videoWidth > 0 && v.videoHeight > 0) {
      fittedForReqRef.current = reqIdRef.current;
      const ratio = v.videoWidth / v.videoHeight;
      const barH = req?.siblings?.length ? 36 : 0;
      const w = getCurrentWindow();
      void w
        .isFullscreen()
        .then((fs) => {
          if (fs) return;
          const maxW = Math.max(400, Math.min(1280, window.screen.availWidth * 0.78));
          const maxH = Math.max(240, Math.min(840, window.screen.availHeight * 0.78) - barH);
          let tw = Math.min(v.videoWidth, maxW);
          let th = tw / ratio;
          if (th > maxH) {
            th = maxH;
            tw = th * ratio;
          }
          tw = Math.max(400, Math.min(maxW, tw));
          th = Math.max(240, Math.min(maxH, th));
          return w.setSize(new LogicalSize(Math.round(tw), Math.round(th + barH)));
        })
        .catch(() => {});
    }
  };

  const handleError = () => {
    if (!req) return;
    // Server presigned URLs expire after 10 min: refresh and seek back transparently.
    if (req.fileId && retriesRef.current < 2) {
      retriesRef.current += 1;
      const cur = videoRef.current?.currentTime;
      const resumeAt = cur != null && Number.isFinite(cur) && cur > 0 ? cur : req.time ?? null;
      void loadSource(req, resumeAt, true);
      return;
    }
    setFailed(true);
  };

  const seekSibling = (start: number) => {
    const v = videoRef.current;
    if (!v) return;
    v.currentTime = Math.max(0, start);
    void v.play().catch(() => {});
  };

  const siblings = req?.siblings ?? [];

  return (
    <div className="vidwin">
      {siblings.length > 0 && (
        <header className="vidwin-bar">
          <span className="vidwin-bar-label">{t('video.items')}</span>
          <div className="vidwin-timeline" role="list">
            {siblings.map((sib, idx) => {
              const span = sib.end != null ? `${clock(sib.start)}–${clock(sib.end)}` : clock(sib.start);
              return (
                <button
                  key={sib.uid || sib.id || `${sib.start}-${idx}`}
                  type="button"
                  role="listitem"
                  className={`vidwin-seg${sib.discarded ? ' dropped' : ''}`}
                  onClick={() => seekSibling(sib.start)}
                >
                  <span className="vidwin-seg-t">{span}</span>
                  {sib.title ? <span className="vidwin-seg-lbl">{sib.title}</span> : null}
                </button>
              );
            })}
          </div>
        </header>
      )}
      <main className="vidwin-stage">
        {src && !failed && (
          <video
            ref={videoRef}
            key={src}
            className="vidwin-video"
            src={src}
            controls
            playsInline
            preload="auto"
            onLoadedMetadata={handleLoadedMetadata}
            onError={handleError}
          />
        )}
        {loading && (
          <div className="vidwin-state">
            <span>{t('video.loading')}</span>
          </div>
        )}
        {failed && !loading && (
          <div className="vidwin-state">
            <span>{t('video.load_failed')}</span>
            {req && (
              <button
                type="button"
                className="vidwin-retry"
                onClick={() => {
                  retriesRef.current = 0;
                  void loadSource(req, req.time ?? null, !req.path);
                }}
              >
                {t('video.retry')}
              </button>
            )}
          </div>
        )}
      </main>
    </div>
  );
}
