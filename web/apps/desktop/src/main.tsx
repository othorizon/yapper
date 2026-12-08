import { lazy, StrictMode, Suspense } from 'react';
import { createRoot } from 'react-dom/client';
import { REMOTE_CONTROL_AVAILABLE } from './capabilities';
import '@blurt/ui/tokens.css';
import '@blurt/ui/base.css';
import '@blurt/icons/mascot.css';
import '@blurt/icons/peep-l';
import './styles.css';

const App = lazy(() => import('./App'));
const ViewerWindow = lazy(() => import('./viewer/ViewerWindow').then((m) => ({ default: m.ViewerWindow })));
const RemoteBanner = lazy(() => import('./viewer/RemoteBanner').then((m) => ({ default: m.RemoteBanner })));
const VideoWindow = lazy(() => import('./video/VideoWindow'));

// the browser's own menu (Back / Refresh / Print) only where it is useful: in a text field or over selected text
// (cut, copy, paste); the
// app's own right-click menus call preventDefault themselves. Its reload / find / print keys are off (lib.rs).
document.addEventListener('contextmenu', (e) => {
  const el = e.target as HTMLElement | null;
  if (el?.closest('input, textarea, [contenteditable=""], [contenteditable="true"]') || window.getSelection()?.toString()) return;
  e.preventDefault();
});

// secondary windows: video player (video.rs opens index.html?video=1), a computer's window (viewer.rs opens
// index.html?viewer=<host id>), the remote-control bar (remote.rs opens index.html?banner=1), or the main window
const params = new URLSearchParams(location.search);
const viewer = params.get('viewer');
const isVideo = params.has('video');
createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <Suspense fallback={null}>
      {isVideo ? (
        <VideoWindow />
      ) : REMOTE_CONTROL_AVAILABLE && params.has('banner') ? (
        <RemoteBanner />
      ) : REMOTE_CONTROL_AVAILABLE && viewer ? (
        <ViewerWindow id={viewer} />
      ) : (
        <App />
      )}
    </Suspense>
  </StrictMode>,
);
