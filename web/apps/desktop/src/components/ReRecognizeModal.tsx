// Re-recognize (重新识别 / Transcribe Again) modal for Dictation History:
// previews speech recognition + polish on the kept local or cloud recording without modifying history or clipboard,
// shows an inline diff against the current text, and replaces only when the user clicks Replace.
import { Fragment, useCallback, useEffect, useRef, useState } from 'react';
import { Icon } from '@blurt/icons';
import { api, inTauri, listen, type DictationEntry, type ReRecognizePreview } from '../api';
import * as D from '../dictation';
import { t, type DesktopI18nKey } from '../i18n';

type Phase = 'downloading' | 'running' | 'done' | 'error';

export function deriveOriginalChunks(entry: DictationEntry): number | null {
  if (typeof entry.asr_chunks === 'number' && entry.asr_chunks > 0) return entry.asr_chunks;
  if (Array.isArray(entry.pieces) && entry.pieces.length > 0) return entry.pieces.length;
  return null;
}

export function ReRecognizeModal({
  entry,
  modelName,
  onApplied,
  onClose,
}: {
  entry: DictationEntry;
  modelName: (id: string) => string;
  onApplied: () => Promise<void>;
  onClose: () => void;
}) {
  const needsDownload = !entry.audio_path && !!entry.cloud_has_audio;
  const [phase, setPhase] = useState<Phase>(needsDownload ? 'downloading' : 'running');
  const [preview, setPreview] = useState<ReRecognizePreview | null>(null);
  const [errorKey, setErrorKey] = useState<DesktopI18nKey | ''>('');
  const [applying, setApplying] = useState(false);
  const [applyError, setApplyError] = useState('');

  const jobIdRef = useRef('');
  const phaseRef = useRef<Phase>(phase);
  phaseRef.current = phase;
  const fallbackTimerRef = useRef<ReturnType<typeof setTimeout>>(undefined);

  const cancelInFlight = useCallback(() => {
    clearTimeout(fallbackTimerRef.current);
    const jid = jobIdRef.current;
    jobIdRef.current = '';
    if (jid && (phaseRef.current === 'downloading' || phaseRef.current === 'running')) {
      api.dictationReRecognizeCancel(jid).catch(() => {});
    }
  }, []);

  const cancelAndClose = useCallback(() => {
    if (applying) return;
    cancelInFlight();
    onClose();
  }, [applying, cancelInFlight, onClose]);

  const start = useCallback(async () => {
    cancelInFlight();
    const jid = `rerec-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
    jobIdRef.current = jid;
    setPreview(null);
    setErrorKey('');
    setApplyError('');
    setPhase(needsDownload ? 'downloading' : 'running');

    if (needsDownload && !inTauri) {
      fallbackTimerRef.current = setTimeout(() => {
        if (jobIdRef.current === jid) {
          setPhase((cur) => (cur === 'downloading' ? 'running' : cur));
        }
      }, 450);
    }

    try {
      const res = await api.dictationReRecognizePreview(entry.id, jid);
      if (jobIdRef.current !== jid) return;
      clearTimeout(fallbackTimerRef.current);
      setPreview(res);
      setPhase('done');
    } catch (err) {
      if (jobIdRef.current !== jid) return;
      clearTimeout(fallbackTimerRef.current);
      const msg = String(err);
      if (msg.includes('[cancelled]')) return;
      if (msg.includes('[retry_gone]')) setErrorKey('dictation_page.rerecognize.error.gone');
      else if (msg.includes('[nothing]')) setErrorKey('dictation_page.rerecognize.error.nothing');
      else setErrorKey('dictation_page.rerecognize.error.generic');
      setPhase('error');
    }
  }, [cancelInFlight, entry.id, needsDownload]);

  useEffect(() => {
    void start();
    const off = listen<{ job_id?: string; phase?: string }>('dictation://rerecognize-phase', (p) => {
      if (p.job_id && p.job_id === jobIdRef.current && p.phase === 'transcribing') {
        setPhase((cur) => (cur === 'downloading' ? 'running' : cur));
      }
    });
    return () => {
      off();
      cancelInFlight();
    };
  }, [start, cancelInFlight]);

  useEffect(() => {
    const onKey = (ev: KeyboardEvent) => {
      if (ev.key === 'Escape') {
        ev.preventDefault();
        ev.stopPropagation();
        cancelAndClose();
      }
    };
    window.addEventListener('keydown', onKey, true);
    return () => window.removeEventListener('keydown', onKey, true);
  }, [cancelAndClose]);

  const apply = async () => {
    if (!preview || applying) return;
    setApplying(true);
    setApplyError('');
    try {
      await api.dictationReRecognizeApply(entry.id, preview);
      await onApplied();
      onClose();
    } catch (err) {
      setApplyError(String(err));
      setApplying(false);
    }
  };

  const currentText = D.finalText(entry);
  const same = preview != null && preview.text.trim() === currentText.trim();
  const origChunks = deriveOriginalChunks(entry);

  const formatChunks = (n: number | null | undefined) => {
    if (n == null || n <= 0) return t('dictation_page.rerecognize.chunks.unknown');
    if (n === 1) return t('dictation_page.rerecognize.chunks.whole');
    return t('dictation_page.rerecognize.chunks.parts', { n });
  };

  const formatPolish = (polished: string | null | undefined, fellBack: boolean | undefined, model: string | null | undefined) =>
    polished == null && !fellBack
      ? t('dictation_page.info.polish.off')
      : model
        ? modelName(model)
        : t('dictation_page.info.polished');

  return (
    <div className="overlay" onClick={cancelAndClose}>
      <div
        className="sheet dict-rerec"
        role="dialog"
        aria-modal="true"
        aria-labelledby="dict-rerec-title"
        data-testid="dictation-rerecognize-modal"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="dict-rerec-head">
          <h3 id="dict-rerec-title">{t('dictation_page.rerecognize')}</h3>
        </div>

        <div className="dict-rerec-body">
          <div className="dict-rerec-section">
            <div className="dict-rerec-label">
              <span>{t('dictation_page.rerecognize.current')}</span>
              {entry.corrected != null && <span className="dict-tag">{t('dictation_page.corrected')}</span>}
            </div>
            <div className="dict-rerec-box">{currentText}</div>
          </div>

          {(phase === 'downloading' || phase === 'running') && (
            <div className="dict-rerec-status" role="status">
              <span className="mw-spinner" aria-hidden="true" />
              <span>{t(phase === 'downloading' ? 'dictation_page.rerecognize.downloading' : 'dictation_page.rerecognize.running')}</span>
            </div>
          )}

          {phase === 'error' && (
            <div className="dict-rerec-error" role="alert">
              <Icon name="warning" size={15} />
              <span>{t(errorKey || 'dictation_page.rerecognize.error.generic')}</span>
            </div>
          )}

          {phase === 'done' && preview && (
            <>
              {same ? (
                <div className="dict-rerec-same" role="status">
                  <Icon name="check" size={15} />
                  <span>{t('dictation_page.rerecognize.same')}</span>
                </div>
              ) : (
                <div className="dict-rerec-section">
                  <div className="dict-rerec-label">
                    <span>{t('dictation_page.rerecognize.new')}</span>
                  </div>
                  <div className="dict-rerec-box dict-changes">
                    <div className="dict-read dict-rerec-diff-text">
                      {D.changes(currentText, preview.text).map((r, i, all) =>
                        r.op === 'removed' ? (
                          <Fragment key={i}>
                            <del>{r.text}</del>
                            {all[i + 1]?.op === 'added' ? ' ' : ''}
                          </Fragment>
                        ) : r.op === 'added' ? (
                          <ins key={i}>{r.text}</ins>
                        ) : (
                          <Fragment key={i}>{r.text}</Fragment>
                        ),
                      )}
                    </div>
                  </div>
                </div>
              )}

              <details className="dict-rerec-details" data-testid="dictation-rerecognize-details">
                <summary>{t('dictation_page.rerecognize.details')}</summary>
                <div className="dict-rerec-grid">
                  <div className="dict-rerec-gh" />
                  <div className="dict-rerec-gh">{t('dictation_page.rerecognize.details.original')}</div>
                  <div className="dict-rerec-gh">{t('dictation_page.rerecognize.details.new')}</div>

                  <div className="dict-rerec-gk">{t('dictation_page.rerecognize.details.raw')}</div>
                  <div className="dict-rerec-gv dict-rerec-raw">{entry.raw || '—'}</div>
                  <div className="dict-rerec-gv dict-rerec-raw">{preview.raw || '—'}</div>

                  <div className="dict-rerec-gk">{t('dictation_page.rerecognize.details.mode')}</div>
                  <div className="dict-rerec-gv">{formatChunks(origChunks)}</div>
                  <div className="dict-rerec-gv">{formatChunks(preview.asr_chunks)}</div>

                  <div className="dict-rerec-gk">{t('dictation_page.info.asr')}</div>
                  <div className="dict-rerec-gv">{entry.asr_model ? modelName(entry.asr_model) : '—'}</div>
                  <div className="dict-rerec-gv">{preview.asr_model ? modelName(preview.asr_model) : '—'}</div>

                  <div className="dict-rerec-gk">{t('dictation_page.info.polish')}</div>
                  <div className="dict-rerec-gv">{formatPolish(entry.polished, entry.fell_back, entry.model)}</div>
                  <div className="dict-rerec-gv">{formatPolish(preview.polished, preview.fell_back, preview.model)}</div>
                </div>
              </details>
            </>
          )}

          {applyError && <p className="warn small dict-rerec-apply-err">{applyError}</p>}
        </div>

        <div className="dict-rerec-foot">
          {(phase === 'downloading' || phase === 'running') && (
            <button autoFocus onClick={cancelAndClose}>{t('action.cancel')}</button>
          )}
          {phase === 'done' && same && (
            <button autoFocus className="primary" onClick={cancelAndClose}>{t('dictation_page.rerecognize.done')}</button>
          )}
          {phase === 'done' && !same && (
            <>
              <button disabled={applying} onClick={cancelAndClose}>{t('dictation_page.rerecognize.keep')}</button>
              <button
                autoFocus
                className={`primary ${applying ? 'busy' : ''}`}
                disabled={applying}
                data-testid="dictation-rerecognize-replace"
                onClick={() => void apply()}
              >
                {applying && <span className="mw-spinner" aria-hidden="true" />}
                {t('dictation_page.rerecognize.replace')}
              </button>
            </>
          )}
          {phase === 'error' && (
            <>
              <button onClick={cancelAndClose}>{t('dictation_page.rerecognize.close')}</button>
              <button autoFocus className="primary" onClick={() => void start()}>{t('dictation_page.rerecognize.retry')}</button>
            </>
          )}
        </div>
      </div>
    </div>
  );
}
