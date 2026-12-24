import { useId, useRef, useState, type FormEvent } from 'react';
import { Link } from '@tanstack/react-router';
import { isMissingEndpoint, useCanSystem } from '../../api/ops';
import { Combobox } from '../../components/Combobox';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { CopyButton } from '../../components/CopyButton';
import { DataTable, type Column } from '../../components/DataTable';
import { ErrorNote } from '../../components/ErrorNote';
import { PageHeader } from '../../components/PageHeader';
import { Panel } from '../../components/Panel';
import { Pill } from '../../components/Pill';
import { EmptyState, ErrorMessage } from '../../components/States';
import { Time } from '../../components/Time';
import { errorText } from '../../lib/apiError';
import { DOCS } from '../../lib/docs';
import { formatBytes, formatCount } from '../../lib/format';
import {
  ecosystemOfFile,
  importProblem,
  OSV_ECOSYSTEMS,
  useDeleteOsvDataset,
  useImportOsvDataset,
  useOsvDatabase,
  type OSVDataset,
} from './osvDatabaseApi';
import './vulnerabilities.css';

/**
 * Vulnerabilities › Advisory database: the OSV exports imported for a server
 * that cannot reach api.osv.dev, and whether the scanner reads them.
 * Reading needs system:security:read, importing and deleting
 * system:security:admin.
 */
export function AdvisoryDatabasePage() {
  const canAdmin = useCanSystem('security', 'admin');
  const q = useOsvDatabase();
  const del = useDeleteOsvDataset();
  const [deleting, setDeleting] = useState<OSVDataset | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const db = q.data;
  const offline = db?.source === 'offline';
  const datasets = db?.datasets ?? [];
  const missing = OSV_ECOSYSTEMS.filter((e) => !datasets.some((d) => d.name.toLowerCase() === e.toLowerCase()));

  const columns: Column<OSVDataset>[] = [
    { key: 'name', header: 'Ecosystem', className: 'col-first', cell: (d) => <strong>{d.name}</strong> },
    {
      key: 'size',
      header: 'Advisories',
      cell: (d) => (
        <span>
          {formatCount(d.vulns)}
          <span className="meta"> · {formatCount(d.packages)} packages</span>
        </span>
      ),
    },
    { key: 'newest', priority: 2, header: 'Newest advisory', className: 'muted nowrap', cell: (d) => (d.newest ? <Time value={d.newest} mode="date" /> : '—') },
    {
      key: 'imported',
      header: 'Imported',
      className: 'nowrap',
      cell: (d) => (
        <span>
          <Time value={d.imported_at} mode="relative" />
          {d.imported_by && <span className="meta"> · {d.imported_by}</span>}
        </span>
      ),
    },
    {
      key: 'sha',
      priority: 3,
      header: 'SHA-256',
      cell: (d) => (
        <span className="facts__mono facts__copy">
          <span title={d.sha256}>{d.sha256.slice(0, 12)}</span>
          <CopyButton text={d.sha256} label={`Copy SHA-256 of the ${d.name} export`} />
        </span>
      ),
    },
    {
      key: 'actions',
      header: <span className="visually-hidden">Actions</span>,
      className: 'col-last nowrap',
      cell: (d) =>
        canAdmin && (
          <button
            type="button"
            className="button button--ghost-danger button--sm"
            aria-label={`Delete ${d.name}`}
            onClick={() => {
              del.reset();
              setDeleting(d);
            }}
          >
            Delete
          </button>
        ),
    },
  ];

  return (
    <div className="screen advisory-db">
      <PageHeader
        eyebrow={<Link to="/vulnerabilities">Vulnerabilities</Link>}
        title="Advisory database"
        description="For a server that cannot reach api.osv.dev: OSV's own exports, downloaded on a connected machine and imported here."
      />
      <p className="visually-hidden" role="status">
        {notice ?? ''}
      </p>
      {notice && (
        <div className="notice">
          <span aria-hidden="true">{notice}</span>
          <button type="button" className="button button--secondary button--sm" onClick={() => setNotice(null)}>
            Dismiss
          </button>
        </div>
      )}

      {q.isError ? (
        isMissingEndpoint(q.error) ? (
          <Panel>
            <EmptyState title="No offline advisory database on this server">
              This server scans with the OSV API only. Its version or configuration has no offline OSV database.
            </EmptyState>
          </Panel>
        ) : (
          <ErrorNote what="the advisory database" error={q.error} privilege="system:security:read" onRetry={() => void q.refetch()} />
        )
      ) : (
        <>
          <Panel title="Source" titleId="osv-source-title" aria-busy={q.isPending || undefined}>
            {db ? (
              <div className="advisory-db__source">
                <Pill tone={offline ? 'ok' : 'info'}>{offline ? 'Offline database' : 'OSV API'}</Pill>
                <p className="meta">
                  {offline ? (
                    <>
                      The scanner reads the datasets below (<code className="inline-code">scanning.osv.source: offline</code>). Packages of an ecosystem
                      without a dataset are not checked for known vulnerabilities.
                    </>
                  ) : (
                    <>
                      The scanner asks api.osv.dev. Datasets imported here are used once <code className="inline-code">scanning.osv.source</code> is{' '}
                      <code className="inline-code">offline</code> in hangar.yaml.
                    </>
                  )}{' '}
                  <a href={DOCS.offlineOsv} target="_blank" rel="noreferrer">
                    How to download and import
                  </a>
                </p>
                {offline && missing.length > 0 && <p className="meta">Not imported: {missing.join(', ')}.</p>}
              </div>
            ) : (
              <p className="meta">Loading…</p>
            )}
          </Panel>

          {canAdmin && db && <ImportPanel datasets={datasets} offline={offline} onImported={setNotice} />}

          <Panel flush title="Datasets" titleId="osv-datasets-title">
            <DataTable
              caption="Imported OSV datasets"
              columns={columns}
              rows={datasets}
              rowKey={(d) => d.name}
              loading={q.isPending}
              busy={q.isFetching}
              minWidth={720}
              empty={canAdmin ? 'No export imported yet. Import one above.' : 'No export imported yet. Importing one needs system:security:admin.'}
            />
          </Panel>
        </>
      )}

      {deleting && (
        <ConfirmDialog
          title={`Delete the ${deleting.name} dataset?`}
          confirmLabel="Delete dataset"
          tone="danger"
          busy={del.isPending}
          error={del.error ? errorText(del.error, { action: 'delete the dataset', status: { 403: 'Deleting a dataset needs system:security:admin.' } }) : null}
          onClose={() => setDeleting(null)}
          onConfirm={() =>
            del.mutate(deleting.name, {
              onSuccess: () => {
                setNotice(`Deleted the ${deleting.name} dataset.`);
                setDeleting(null);
              },
            })
          }
        >
          <p>
            Its {formatCount(deleting.vulns)} advisories are removed.
            {offline
              ? ` ${deleting.name} packages are not checked for known vulnerabilities until the export is imported again; every repository is rescanned now.`
              : ' The scanner reads the OSV API, so scans do not change.'}
          </p>
        </ConfirmDialog>
      )}
    </div>
  );
}

function ImportPanel({ datasets, offline, onImported }: { datasets: OSVDataset[]; offline: boolean; onImported: (msg: string) => void }) {
  const id = useId();
  const fileRef = useRef<HTMLInputElement>(null);
  const [dataset, setDataset] = useState('');
  const [file, setFile] = useState<File | null>(null);
  const [errors, setErrors] = useState<{ dataset?: string; file?: string }>({});
  const imp = useImportOsvDataset();
  const existing = datasets.find((d) => d.name === dataset.trim());

  const choose = (files: FileList | null) => {
    const f = files?.[0] ?? null;
    setFile(f);
    setErrors((e) => ({ ...e, file: undefined }));
    // hangar osv download names each export after its ecosystem.
    const guess = f ? ecosystemOfFile(f.name) : '';
    if (guess && !dataset.trim()) setDataset(guess);
  };

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const problem = importProblem(dataset, file);
    setErrors(problem ?? {});
    if (problem || !file) return;
    const name = dataset.trim();
    imp.mutate(
      { dataset: name, file },
      {
        onSuccess: (r) => {
          onImported(
            `${r.replaced ? 'Replaced' : 'Imported'} ${r.name}: ${formatCount(r.vulns)} advisories for ${formatCount(r.packages)} packages.${offline ? ' Every repository is being rescanned.' : ''}`,
          );
          setDataset('');
          setFile(null);
          if (fileRef.current) fileRef.current.value = '';
        },
      },
    );
  };

  const err = (k: 'dataset' | 'file') =>
    errors[k] && (
      <span id={`${id}-${k}-error`} className="field__error" role="alert">
        {errors[k]}
      </span>
    );

  return (
    <Panel title="Import an export" titleId="osv-import-title">
      <form className="advisory-db__import" onSubmit={submit} noValidate>
        <div className="field">
          <label className="field__label" htmlFor={`${id}-dataset`}>
            Ecosystem
          </label>
          <Combobox
            id={`${id}-dataset`}
            className="input"
            value={dataset}
            options={OSV_ECOSYSTEMS}
            placeholder="PyPI"
            autoComplete="off"
            spellCheck={false}
            onChange={(v) => {
              setDataset(v);
              setErrors((e) => ({ ...e, dataset: undefined }));
            }}
            aria-invalid={errors.dataset ? true : undefined}
            aria-describedby={errors.dataset ? `${id}-dataset-error` : `${id}-dataset-hint`}
          />
          {errors.dataset ? (
            err('dataset')
          ) : (
            <span id={`${id}-dataset-hint`} className="field__hint">
              {existing ? (
                <>
                  Replaces the {existing.name} dataset imported <Time value={existing.imported_at} mode="relative" inline />
                </>
              ) : (
                'As OSV names it, such as PyPI, Maven, Debian or Rocky Linux'
              )}
            </span>
          )}
        </div>
        <div className="field">
          <label className="field__label" htmlFor={`${id}-file`}>
            Export file
          </label>
          <input
            ref={fileRef}
            id={`${id}-file`}
            type="file"
            accept=".zip,application/zip"
            className="input"
            onChange={(e) => choose(e.target.files)}
            aria-invalid={errors.file ? true : undefined}
            aria-describedby={errors.file ? `${id}-file-error` : `${id}-file-hint`}
          />
          {errors.file ? (
            err('file')
          ) : (
            <span id={`${id}-file-hint`} className="field__hint">
              {file ? (
                `${file.name} · ${formatBytes(file.size)}`
              ) : (
                <>
                  OSV&apos;s <code className="inline-code">all.zip</code> of the ecosystem, or the file <code className="inline-code">hangar osv download</code> wrote
                </>
              )}
            </span>
          )}
        </div>
        <div className="advisory-db__actions">
          <button type="submit" className="button button--primary" disabled={imp.isPending}>
            {imp.isPending ? 'Importing…' : 'Import'}
          </button>
          {imp.isPending && <span className="meta">Uploading and reading the export; large ones take a few minutes.</span>}
        </div>
        {imp.isError && (
          <ErrorMessage
            error={imp.error}
            message={errorText(imp.error, { action: 'import the export', status: { 403: 'Importing needs system:security:admin.' } })}
            className="form-error"
          />
        )}
      </form>
    </Panel>
  );
}
