import { useContext, useEffect, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { ToastRegionContext } from '../lib/toastRegion';
import { IconAlert, IconCheck, IconClose } from './icons';

/**
 * A short confirmation at the bottom of the screen, announced politely
 * through the shell's live region. It stays until closed or `timeoutMs`
 * passes; actions inside it stay reachable.
 */
export function Toast({
  children,
  onClose,
  timeoutMs = 10_000,
  tone,
}: {
  children: ReactNode;
  onClose: () => void;
  timeoutMs?: number;
  tone?: 'error';
}) {
  useEffect(() => {
    const t = setTimeout(onClose, timeoutMs);
    return () => clearTimeout(t);
  }, [onClose, timeoutMs]);
  const region = useContext(ToastRegionContext);
  const toast = (
    <div className={tone === 'error' ? 'toast toast--error glass' : 'toast glass'} role={region ? undefined : 'status'}>
      <span className="toast__icon" aria-hidden="true">
        {tone === 'error' ? <IconAlert size={16} /> : <IconCheck size={16} />}
      </span>
      <div className="toast__body">{children}</div>
      <button type="button" className="icon-button icon-button--sm toast__close" aria-label="Dismiss" onClick={onClose}>
        <IconClose size={16} />
      </button>
    </div>
  );
  return region ? createPortal(toast, region) : toast;
}
