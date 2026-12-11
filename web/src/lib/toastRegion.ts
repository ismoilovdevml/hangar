import { createContext } from 'react';

/**
 * The live region toasts render into. The app shell keeps it mounted, so a
 * screen reader already watches it when a toast appears: a region created
 * together with its text is often not announced. Null (tests, pages outside
 * the shell) renders the toast in place as its own status region.
 */
export const ToastRegionContext = createContext<HTMLElement | null>(null);
