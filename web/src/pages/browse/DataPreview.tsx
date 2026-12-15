import { useQuery } from '@tanstack/react-query';
import { apiFetch } from '../../api/client';
import type { DataPreview } from '../../api/types';
import { Dialog } from '../../components/Dialog';
import { ErrorNote } from '../../components/ErrorNote';
import { Loading } from '../../components/States';
import { formatCompact } from '../../lib/format';

/** Whether Hangar previews a file of this name (GET /components/{id}/preview). */
export function previewable(path: string): boolean {
  return /\.(parquet|csv|tsv|jsonl|ndjson)$/i.test(path);
}

export function useComponentPreview(id: string, path: string, assetId?: string) {
  return useQuery({
    queryKey: assetId ? ['assets', 'preview', assetId] : ['components', 'preview', id, path],
    retry: false,
    staleTime: 5 * 60_000,
    queryFn: ({ signal }) =>
      assetId
        ? // A file by itself (raw repositories): GET /assets/{id}/preview.
          apiFetch<DataPreview>(`/assets/${encodeURIComponent(assetId)}/preview`, { signal })
        : apiFetch<DataPreview>(`/components/${encodeURIComponent(id)}/preview`, { query: { path }, signal }),
  });
}

const FORMAT: Record<string, string> = { parquet: 'Parquet', csv: 'CSV', tsv: 'TSV', jsonl: 'JSON Lines' };

/** The columns and first rows of a data file, in a dialog. */
export function DataPreviewDialog({
  componentId,
  assetId,
  path,
  onClose,
}: {
  componentId?: string;
  assetId?: string;
  path: string;
  onClose: () => void;
}) {
  const q = useComponentPreview(componentId ?? '', path, assetId);
  const p = q.data;
  const summary = p
    ? `${FORMAT[p.format] ?? p.format} · ${p.columns.length} column${p.columns.length === 1 ? '' : 's'} · ${
        p.total_rows >= 0 ? `${formatCompact(p.total_rows)} rows, first ${p.rows.length} shown` : `first ${p.rows.length} rows${p.truncated ? '' : ' (all)'}`
      }`
    : undefined;
  return (
    <Dialog title={path} description={summary} onClose={onClose} wide>
      {q.isPending ? (
        <Loading label="Reading the file…" />
      ) : q.isError ? (
        <ErrorNote what="a preview of this file" error={q.error} onRetry={() => void q.refetch()} />
      ) : p && p.rows.length === 0 ? (
        <p className="meta">The file has no rows{p.truncated ? ' small enough to preview' : ''}.</p>
      ) : (
        p && (
          <div className="data-preview" tabIndex={0} role="region" aria-label={`Rows of ${path}`}>
            <table className="data-preview__table">
              <caption className="visually-hidden">First rows of {path}</caption>
              <thead>
                <tr>
                  {p.columns.map((c) => (
                    <th key={c.name} scope="col">
                      {c.name}
                      {c.type && <span className="data-preview__type">{c.type}</span>}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {p.rows.map((row, i) => (
                  <tr key={i}>
                    {row.map((v, j) => (
                      <td key={j} className={v === 'null' ? 'data-preview__null' : undefined}>
                        {v}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )
      )}
    </Dialog>
  );
}
