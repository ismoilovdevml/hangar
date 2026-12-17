import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './App';
import { initTheme } from './lib/theme';
import './styles/index.css';

// Before the first render, so a dark theme never flashes light.
initTheme();

// A tab opened before an upgrade asks for page scripts the server no longer
// has: load the new release instead of failing. At most once a minute, so a
// broken deployment shows its error instead of reloading forever.
window.addEventListener('vite:preloadError', (event) => {
  const key = 'hangar:stale-reload';
  try {
    if (Date.now() - Number(sessionStorage.getItem(key) ?? 0) < 60_000) return;
    sessionStorage.setItem(key, String(Date.now()));
  } catch {
    return;
  }
  event.preventDefault();
  window.location.reload();
});

async function enableMocks() {
  if (import.meta.env.VITE_API_MOCKS !== 'true') return;
  if (import.meta.env.VITE_DEMO === 'true') {
    const boot = await import('./demo/boot');
    boot.openHashLink();
    boot.followHashLinks();
  }
  const { startMockWorker } = await import('./mocks/browser');
  await startMockWorker();
  if (import.meta.env.VITE_DEMO === 'true') {
    // The demo shows image scanning (Trivy) configured, so the image with a
    // critical finding on the Overview opens on its findings.
    const { findingsState } = await import('./mocks/findings');
    findingsState.images = true;
  }
}

void enableMocks().then(() => {
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <App />
    </StrictMode>,
  );
});
