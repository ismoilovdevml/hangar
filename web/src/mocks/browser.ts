import { setupWorker } from 'msw/browser';
import { HttpNetworkFrame } from 'msw/experimental';
import { handlers } from './handlers';

export const worker = setupWorker(...handlers);

export function startMockWorker() {
  return worker.start({
    // The worker sits next to index.html, so its scope follows the build's base path.
    serviceWorker: { url: `${import.meta.env.BASE_URL}mockServiceWorker.js` },
    // The public demo keeps the console clean; local mock mode logs each request.
    quiet: import.meta.env.VITE_DEMO === 'true',
    onUnhandledFrame({ frame, defaults }) {
      // Only complain about API calls; assets and fonts pass through silently.
      if (frame instanceof HttpNetworkFrame && new URL(frame.data.request.url).pathname.startsWith('/api/')) defaults.warn();
    },
  });
}
