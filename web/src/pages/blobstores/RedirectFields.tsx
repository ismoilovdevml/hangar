import type { RedirectDraft } from '../../lib/blobStores';

/** The fields of a form whose draft holds a RedirectDraft; set updates one of them. */
export function RedirectFields({ id, d, set }: { id: string; d: RedirectDraft; set: (k: keyof RedirectDraft, v: string | boolean) => void }) {
  return (
    <>
      <label className="checkbox field--wide">
        <input type="checkbox" checked={d.redirectDownloads} onChange={(e) => set('redirectDownloads', e.target.checked)} />
        Send large downloads straight to the bucket (a 307 to a URL valid 15 minutes, after access and policy checks)
      </label>
      {d.redirectDownloads && (
        <>
          <div className="field">
            <label htmlFor={`${id}-redirect-endpoint`} className="field__label">
              Endpoint clients reach the bucket at
            </label>
            <input
              id={`${id}-redirect-endpoint`}
              className="input input--mono"
              type="text"
              autoComplete="off"
              spellCheck={false}
              placeholder="The endpoint above"
              value={d.redirectEndpoint}
              aria-describedby={`${id}-redirect-endpoint-hint`}
              onChange={(e) => set('redirectEndpoint', e.target.value)}
            />
            <span id={`${id}-redirect-endpoint-hint`} className="field__hint">
              Needed when the endpoint is only reachable inside Hangar's network (http://minio:9000).
            </span>
          </div>
          <div className="field">
            <label htmlFor={`${id}-redirect-min`} className="field__label">
              From blobs of (MiB)
            </label>
            <input
              id={`${id}-redirect-min`}
              className="input"
              type="number"
              min={1}
              placeholder="64"
              value={d.redirectMinMiB}
              onChange={(e) => set('redirectMinMiB', e.target.value)}
            />
          </div>
        </>
      )}
    </>
  );
}
