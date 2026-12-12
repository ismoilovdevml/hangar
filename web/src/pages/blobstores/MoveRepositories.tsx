import { useId, useMemo, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { useAllRepositories, useMoveRepositories } from '../../api/catalog';
import type { TaskRun } from '../../api/opsTypes';
import type { BlobStore } from '../../api/types';
import { Dialog } from '../../components/Dialog';
import { errorText } from '../../lib/apiError';
import { formatBytes } from '../../lib/format';

/** The button that opens MoveDialog. */
export function MoveRepositoriesButton({ s }: { s: BlobStore }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" className="button button--secondary button--sm" onClick={() => setOpen(true)}>
        Move repositories here
      </button>
      {open && <MoveDialog s={s} onClose={() => setOpen(false)} />}
    </>
  );
}

/**
 * Picks repositories of other stores and starts the move: the server copies
 * every blob into this store, then switches each repository; downloads keep
 * working meanwhile. The run is followed on the Tasks screen.
 */
function MoveDialog({ s, onClose }: { s: BlobStore; onClose: () => void }) {
  const repos = useAllRepositories();
  const move = useMoveRepositories(s.name);
  const [picked, setPicked] = useState<string[]>([]);
  const [filter, setFilter] = useState('');
  const [run, setRun] = useState<TaskRun | null>(null);
  const filterId = useId();
  const candidates = useMemo(
    () =>
      (repos.data ?? [])
        .filter((r) => r.type !== 'group' && r.blob_store && r.blob_store !== s.name)
        .filter((r) => !filter || r.name.includes(filter.trim().toLowerCase()))
        .sort((a, b) => a.name.localeCompare(b.name)),
    [repos.data, s.name, filter],
  );
  const bytes = (repos.data ?? []).filter((r) => picked.includes(r.name)).reduce((n, r) => n + r.size_bytes, 0);
  const toggle = (name: string) => setPicked((p) => (p.includes(name) ? p.filter((x) => x !== name) : [...p, name]));

  if (run) {
    return (
      <Dialog title={`Moving to ${s.name}`} onClose={onClose}>
        <div className="dialog-form">
          <p className="notice" role="status">
            The move started. Each repository keeps serving from its current store until all its files are copied, then switches.
          </p>
          <div className="dialog-actions">
            <Link to="/tasks/$taskId" params={{ taskId: run.task_id }} search={{ run: run.id }} className="button button--secondary">
              Follow the run
            </Link>
            <button type="button" className="button button--primary" onClick={onClose}>
              Done
            </button>
          </div>
        </div>
      </Dialog>
    );
  }

  return (
    <Dialog
      title={`Move repositories to ${s.name}`}
      description="Their files are copied here while they stay in use; each repository then switches in one step. The old copies are freed by blob compaction."
      onClose={onClose}
      dismissible={!move.isPending}
      wide
    >
      <form
        className="dialog-form"
        onSubmit={(e) => {
          e.preventDefault();
          if (picked.length) move.mutate(picked, { onSuccess: setRun });
        }}
      >
        <label className="field__label" htmlFor={filterId}>
          Repositories in other stores
        </label>
        <input
          id={filterId}
          className="input"
          type="search"
          placeholder="Filter by name"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        />
        {repos.isPending ? (
          <p className="meta">Loading…</p>
        ) : candidates.length === 0 ? (
          <p className="meta">{filter ? 'No repository matches.' : 'Every repository with its own files already uses this store.'}</p>
        ) : (
          <ul className="move-list" aria-label="Repositories to move">
            {candidates.map((r) => (
              <li key={r.id}>
                <label className="checkbox">
                  <input type="checkbox" checked={picked.includes(r.name)} onChange={() => toggle(r.name)} />
                  <span className="move-list__name">{r.name}</span>
                  <span className="meta">
                    {r.blob_store} · {formatBytes(r.size_bytes)}
                  </span>
                </label>
              </li>
            ))}
          </ul>
        )}
        {move.error ? <p className="form-error">{errorText(move.error, { action: 'start the move' })}</p> : null}
        <div className="dialog-actions">
          <span className="meta">{picked.length ? `${picked.length} selected · ${formatBytes(bytes)} to copy` : null}</span>
          <button type="button" className="button button--secondary" onClick={onClose} disabled={move.isPending}>
            Cancel
          </button>
          <button type="submit" className="button button--primary" disabled={!picked.length || move.isPending}>
            {move.isPending ? 'Starting…' : 'Start the move'}
          </button>
        </div>
      </form>
    </Dialog>
  );
}
