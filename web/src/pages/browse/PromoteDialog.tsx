import { useId, useState, type FormEvent } from 'react';
import { usePromoteComponent } from '../../api/catalog';
import { useRepositoriesByFormat } from '../../api/hooks';
import type { PublishedComponent } from '../../api/types';
import { Dialog } from '../../components/Dialog';
import { Select } from '../../components/Select';
import { errorText } from '../../lib/apiError';
import { formatBytes } from '../../lib/format';
import { usePermissions } from '../../api/permissions';
import { toast } from '../../lib/toast';

type Gate = '' | 'critical' | 'high' | 'medium' | 'low';

const GATES: { value: Gate; label: string }[] = [
  { value: '', label: 'No vulnerability gate' },
  { value: 'critical', label: 'Refuse with open critical findings' },
  { value: 'high', label: 'Refuse with open high or critical findings' },
  { value: 'medium', label: 'Refuse with open medium or worse findings' },
  { value: 'low', label: 'Refuse with any open finding' },
];

/**
 * Promotes a version into another hosted repository of its format (dev to
 * prod) without rebuilding it. Within one blob store nothing is copied.
 */
export function PromoteDialog({
  c,
  label,
  onClose,
  onMoved,
}: {
  c: PublishedComponent;
  label: string;
  onClose: () => void;
  /** Called after a move, when this version no longer exists where it was shown. */
  onMoved?: (to: string) => void;
}) {
  const repos = useRepositoriesByFormat(c.format);
  const perms = usePermissions();
  const promote = usePromoteComponent();
  const targetId = useId();
  const gateId = useId();
  const targets = (repos.data ?? []).filter((r) => r.type === 'hosted' && r.name !== c.repository && perms.can('write', 'repo', r.name));
  const [target, setTarget] = useState('');
  const [gate, setGate] = useState<Gate>('');
  const [move, setMove] = useState(false);
  const [requireScan, setRequireScan] = useState(false);
  const [note, setNote] = useState('');
  const noteId = useId();
  const canMove = perms.can('delete', 'repo', c.repository);
  const chosen = target || targets[0]?.name || '';
  // Four eyes: promotions into this target wait for a second person.
  const needsApproval = !!targets.find((r) => r.name === chosen)?.config.hosted?.promotion_approval;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!chosen || promote.isPending) return;
    promote.mutate(
      {
        id: c.id,
        repository: chosen,
        move,
        require_scan: !!gate && requireScan,
        ...(gate ? { max_severity: gate } : {}),
        ...(needsApproval && note.trim() ? { note: note.trim() } : {}),
      },
      {
        onSuccess: (r) => {
          onClose();
          if (r.pending) {
            toast(`Promotion of ${label} to ${r.to} is waiting for approval by someone else.`);
            return;
          }
          const how = r.bytes_copied === 0 ? 'no bytes copied' : `${formatBytes(r.bytes_copied)} copied`;
          toast(`${r.moved ? 'Moved' : 'Promoted'} ${label} to ${r.to} (${how}).`);
          if (r.moved) onMoved?.(r.to);
        },
      },
    );
  };

  return (
    <Dialog title={`Promote ${label}`} onClose={onClose} dismissible={!promote.isPending}>
      <form className="dialog-form" onSubmit={submit} noValidate>
        <p className="meta">
          Copies this version from <strong>{c.repository}</strong> to another hosted {c.format} repository, unchanged. Within one blob store no bytes
          are copied.
        </p>
        {repos.isPending ? (
          <p className="meta">Loading repositories…</p>
        ) : repos.isError ? (
          <p className="form-error" role="alert">
            {errorText(repos.error, { action: 'list the repositories' })}
          </p>
        ) : targets.length === 0 ? (
          <p className="meta" role="status">
            No other hosted {c.format} repository you can write to.
          </p>
        ) : (
          <>
            <div className="field">
              <label htmlFor={targetId} className="field__label">
                Target repository
              </label>
              <Select id={targetId} value={chosen} options={targets.map((r) => ({ value: r.name, label: r.name }))} onChange={setTarget} />
            </div>
            <div className="field">
              <label htmlFor={gateId} className="field__label">
                Vulnerability gate
              </label>
              <Select id={gateId} value={gate} options={GATES} onChange={setGate} />
            </div>
            {gate && (
              <label className="checkbox">
                <input type="checkbox" checked={requireScan} onChange={(e) => setRequireScan(e.target.checked)} />
                <span>Refuse it if no scan has looked at it yet</span>
              </label>
            )}
            <label className="checkbox">
              <input type="checkbox" checked={move} disabled={!canMove} onChange={(e) => setMove(e.target.checked)} />
              <span>Move: delete it from {c.repository} afterwards</span>
            </label>
            {needsApproval && (
              <div className="field">
                <p className="notice" role="note">
                  Promotions into <strong>{chosen}</strong> need approval: someone else with write access approves it under Promotions, and only then is
                  it copied.
                </p>
                <label htmlFor={noteId} className="field__label">
                  Note for the approver <span className="field__optional">optional</span>
                </label>
                <textarea id={noteId} className="input" rows={2} maxLength={1000} value={note} onChange={(e) => setNote(e.target.value)} />
              </div>
            )}
          </>
        )}
        {promote.isError && (
          <p className="form-error" role="alert">
            {errorText(promote.error, { action: 'promote it' })}
          </p>
        )}
        <div className="dialog-actions">
          <button type="button" className="button button--secondary" onClick={onClose} disabled={promote.isPending}>
            Cancel
          </button>
          <button type="submit" className="button button--primary" disabled={!chosen || promote.isPending} aria-busy={promote.isPending || undefined}>
            {promote.isPending ? 'Promoting…' : needsApproval ? 'Ask for approval' : move ? 'Move' : 'Promote'}
          </button>
        </div>
      </form>
    </Dialog>
  );
}
