import { useRef, useState, type KeyboardEvent } from 'react';
import { ScalaBuilds } from './ScalaBuilds';
import { getRouteApi, Link, useNavigate } from '@tanstack/react-router';
import { useComponentInfo, useInvalidateBrowse, usePackageHolders } from '../../api/browse';
import { ApiRequestError } from '../../api/client';
import {
  flatItems,
  useAllRepositories,
  downloadSbom,
  useComponent,
  useComponentAssets,
  useComponentDependents,
  useComponentFindings,
  useComponentVersions,
  useDeleteComponent,
  useDeletePackage,
  useRepository,
  PartialDeleteError,
} from '../../api/catalog';
import { useScanComponent, useScanningStatus } from '../../api/findings';
import { usePermissions } from '../../api/permissions';
import type { Asset, ComponentDetail, ComponentInfo, ContainerImage, Finding, PublishedComponent } from '../../api/types';
import { ClientSetup } from '../../components/ClientSetup';
import { CodeBlock } from '../../components/CodeBlock';
import { ConfirmDialog } from '../../components/ConfirmDialog';
import { PromoteDialog } from './PromoteDialog';
import { useRepositoriesByFormat } from '../../api/hooks';
import { CopyButton } from '../../components/CopyButton';
import { DataTable, type Column } from '../../components/DataTable';
import { ErrorNote } from '../../components/ErrorNote';
import { EmptyState, Loading } from '../../components/States';
import { cleanServerMessage, describeError, errorText } from '../../lib/apiError';
import { IconTrash } from '../../components/icons';
import { IconDownload } from '../../components/opsIcons';
import { NotAvailable } from '../../components/NotAvailable';
import { Panel } from '../../components/Panel';
import { BreakableName } from '../../components/BreakableName';
import { Pill } from '../../components/Pill';
import { Toast } from '../../components/Toast';
import { formatBytes, formatCompact, relativeTime } from '../../lib/format';
import { componentName, unsupportedText } from '../../lib/overview';
import { downloadHref, hasVersion, securityPill, type BrowseTab } from '../../lib/packages';
import { repoClientTarget } from '../../lib/repoSettings';
import { TYPE_META } from '../../lib/repositories';
import { useNow } from '../../lib/useNow';
import { toast, toastError } from '../../lib/toast';
import { imageWhere, packageAt, scannable } from '../../lib/vulnerabilities';
import { Fact } from './AssetDetail';
import { ModelCard } from './ModelCard';
import { ModelLineagePanel } from './ModelLineage';
import { EmbeddedLibrariesPanel, ModelScanPanel } from './FileFindings';
import { fileName, scanVerdict, unsafeFiles } from '../../lib/modelScan';
import { DataPreviewDialog, previewable } from './DataPreview';
import { isGGUF, modelOf } from '../../lib/models';
import { dateTime, deleteMessage, shortDigest } from './detailUtil';
import { Time } from '../../components/Time';
import { FormatIcon } from '../../components/FormatIcon';
import { Markdown, MarkdownInline } from '../../components/Markdown';
import { safeHref, safeImageSrc } from '../../components/urlPolicy';

const route = getRouteApi('/app/browse');

interface PackageDetailProps {
  id: string;
  /** Versions of this package found by the lookup, newest first. */
  versions: PublishedComponent[];
}

/** The largest downloadable content file: the package itself. */
const mainAsset = (assets: Asset[]) =>
  assets.filter((a) => a.kind === 'content' && a.download_url).sort((a, b) => b.size_bytes - a.size_bytes)[0];

export function PackageDetail({ id, versions }: PackageDetailProps) {
  const search = route.useSearch();
  const navigate = useNavigate();
  const detail = useComponent(id);
  const c = detail.data && detail.data.id === id ? detail.data : undefined;
  const repo = useRepository(c?.repository);
  const findings = useComponentFindings(c?.id);
  const info = useComponentInfo(c?.id);
  const assets = useComponentAssets(c?.id);
  const perms = usePermissions();
  const remove = useDeleteComponent();
  const removeAll = useDeletePackage();
  const invalidateBrowse = useInvalidateBrowse();
  const [toDelete, setToDelete] = useState<PublishedComponent | null>(null);
  const scanning = useScanningStatus();
  const scan = useScanComponent(id);
  const [scanned, setScanned] = useState<string | null>(null);
  const [deletingAll, setDeletingAll] = useState(false);
  // Promote needs another hosted repository of the format to write to.
  const sameFormat = useRepositoriesByFormat(c?.format);
  const canPromote = !!c && (sameFormat.data ?? []).some((r) => r.type === 'hosted' && r.name !== c.repository && perms.can('write', 'repo', r.name));
  const [promoting, setPromoting] = useState(false);
  const [sbomBusy, setSbomBusy] = useState(false);
  const now = useNow();

  if (detail.isError) {
    return (
      <Panel>
        <ErrorNote what="the package" error={detail.error} onRetry={() => void detail.refetch()} />
      </Panel>
    );
  }
  if (!c) {
    return (
      <Panel aria-busy="true" className="browse-empty">
        <p>Loading…</p>
      </Panel>
    );
  }

  const label = componentName(c);
  const canDelete = perms.can('delete', 'repo', c.repository);
  const canScan = (perms.can('write', 'repo', c.repository) || perms.can('write', 'system', 'security')) && scannable(c.format, scanning.data);
  const runScan = () =>
    scan.mutate(undefined, {
      onSuccess: (r) => {
        if (r.scan.status !== 'ok') return;
        const n = r.summary.findings;
        setScanned(
          n === 0
            ? 'Scan finished: no known vulnerabilities.'
            : `Scan finished: ${n} ${n === 1 ? 'vulnerability' : 'vulnerabilities'}${r.summary.new_findings ? `, ${r.summary.new_findings} new` : ''}.`,
        );
      },
    });
  const pill = securityPill(c.scan);
  const newest = versions[0]?.id === c.id;
  const cached = repo.data?.type === 'proxy';
  const base = { repo: search.repo ?? c.repository, path: search.path, member: search.member, ns: c.namespace || undefined, name: c.name };
  // The tab is always there: without findings to list it says why (not scanned yet, no advisory source…).
  // Used by: the images that contain a package (an image contains none).
  const available: BrowseTab[] = ['readme', 'versions', 'files', 'repositories', 'security', ...(c.format === 'docker' ? [] : ['dependents' as const])];
  const tab: BrowseTab = search.tab && available.includes(search.tab) ? search.tab : 'readme';
  const setTab = (t: BrowseTab) => void navigate({ to: '/browse', search: (s) => ({ ...s, tab: t === 'readme' ? undefined : t }), replace: true });

  /** The search of another version; a version folder selected in the tree follows along. */
  const versionSearch = (v: string) => {
    const suffix = `/${c.version}/`;
    const path = search.path && c.version && search.path.toLowerCase().endsWith(suffix.toLowerCase()) ? `${search.path.slice(0, -suffix.length)}/${v}/` : search.path;
    return { ...base, path, version: v, tab: search.tab };
  };

  const askDelete = (v: PublishedComponent) => {
    remove.reset();
    setToDelete(v);
  };
  const confirmDelete = () => {
    if (!toDelete) return;
    const deleted = toDelete;
    remove.mutate(deleted.id, {
      onSuccess: () => {
        setToDelete(null);
        invalidateBrowse();
        const remaining = versions.filter((v) => v.id !== deleted.id);
        const label = `${componentName(deleted)} ${deleted.version}`.trim();
        toast(
          deleted.id !== c.id || remaining.length
            ? `Deleted ${label} from ${deleted.repository}.`
            : `Deleted ${label}, the last version, from ${deleted.repository}.`,
        );
        if (deleted.id !== c.id) return;
        void navigate({
          to: '/browse',
          // Stay on the package (its newest remaining version) unless the deleted one was the last.
          search: remaining.length ? { ...base, path: search.path?.endsWith(`/${c.version}/`) ? undefined : search.path, tab: search.tab } : { repo: base.repo },
          replace: true,
        });
      },
    });
  };

  const askDeleteAll = () => {
    removeAll.reset();
    setDeletingAll(true);
  };
  const confirmDeleteAll = () =>
    removeAll.mutate(
      versions.map((v) => v.id),
      {
        onSuccess: () => {
          setDeletingAll(false);
          invalidateBrowse();
          void navigate({ to: '/browse', search: { repo: base.repo }, replace: true });
        },
        onError: () => invalidateBrowse(),
      },
    );
  const deleteAllError = (() => {
    if (!removeAll.isError) return null;
    const e = removeAll.error;
    const why = deleteMessage(e instanceof PartialDeleteError ? e.cause : e, 'versions');
    return e instanceof PartialDeleteError && e.deleted > 0 ? `Deleted ${e.deleted} of ${versions.length} versions, then: ${why}` : why;
  })();

  const description = info.data?.description || (typeof c.attributes?.description === 'string' ? c.attributes.description : '');
  const model = modelOf(c);
  const unsafe = unsafeFiles(c);
  const download = mainAsset(flatItems(assets.data));
  const saveSbom = () => {
    setSbomBusy(true);
    const file = `${label.replace(/[/@: ]+/g, '_')}_${c.version}.cdx.json`;
    downloadSbom(c.id, file)
      .catch((err: unknown) => toastError(`The SBOM could not be generated: ${describeError(err).message}`))
      .finally(() => setSbomBusy(false));
  };
  const totalDownloads = versions.reduce((n, v) => n + (v.download_count ?? 0), 0);

  return (
    <div className="pkg-layout">
      <Panel className="pkg-head pkg-layout__main" aria-label={`${label} ${c.version}`}>
        <div className="pkg-head__row">
          <PackageMark format={c.format} iconUrl={info.data?.icon_url} />
          <div className="pkg-head__text">
            <div className="pkg-head__titles">
              <h1 className="pkg-head__title"><BreakableName name={label} /></h1>
              {hasVersion(c.version) && <Pill tone="info">{c.version}</Pill>}
              {newest && versions.length > 1 && <Pill tone="ok">Newest</Pill>}
              {c.signed && <Pill tone="ok">Signed</Pill>}
              {c.quarantined && <Pill tone="bad">Quarantined</Pill>}
              <Pill tone={pill.tone}>{pill.label}</Pill>
            </div>
            <p className="pkg-head__meta">
              {[description, c.platforms?.length ? c.platforms.join(', ') : ''].filter(Boolean).join(' · ')}
              {description || c.platforms?.length ? ' · ' : ''}
              {cached ? 'cached ' : `published by ${c.publisher.display_name} `}
              <time dateTime={c.published_at} title={dateTime(c.published_at)}>
                {relativeTime(c.published_at, now).toLowerCase()}
              </time>
            </p>
            {c.format === 'maven' && <ScalaBuilds repo={c.repository} namespace={c.namespace} name={c.name} />}
            {c.quarantined && c.quarantine_reason && <p className="form-error">Quarantined: {c.quarantine_reason}</p>}
            {unsafe.length > 0 && (
              <p className="form-error">
                Unsafe to load: {unsafe.length === 1 ? fileName(unsafe[0]!) : `${unsafe.length} files`} {unsafe.length === 1 ? 'runs' : 'run'} code when loaded. See
                Model scan.
              </p>
            )}
            {scan.isError && (
              <p className="form-error" role="alert">
                {errorText(scan.error, { action: 'scan this package' })}
              </p>
            )}
            {scan.data && scan.data.scan.status !== 'ok' && (
              <p className="form-error" role="alert">
                The scan did not finish{scan.data.scan.error ? `: ${scan.data.scan.error}` : '.'}
              </p>
            )}
          </div>
          <div className="pkg-head__actions">
            {download?.download_url && (
              <a href={downloadHref(download.download_url)} className="button button--primary" download title={download.path}>
                <IconDownload size={16} /> Download
              </a>
            )}
            <button type="button" className="button button--secondary" disabled={sbomBusy} onClick={saveSbom} title="Software bill of materials (CycloneDX)">
              {sbomBusy ? 'Preparing SBOM…' : 'SBOM'}
            </button>
            {canScan && (
              <button type="button" className="button button--secondary" disabled={scan.isPending} onClick={runScan}>
                {scan.isPending ? 'Scanning…' : 'Scan now'}
              </button>
            )}
            {canPromote && !c.quarantined && (
              <button type="button" className="button button--secondary" onClick={() => setPromoting(true)}>
                Promote
              </button>
            )}
            {versions.length > 1 && (
              <button type="button" className="button button--secondary" onClick={() => setTab('versions')}>
                {versions.length} versions
              </button>
            )}
            <button
              type="button"
              className="button button--danger-outline"
              disabled={!canDelete}
              title={canDelete ? undefined : 'Needs delete rights on this repository'}
              onClick={() => askDelete(c)}
            >
              Delete version
            </button>
          </div>
        </div>

        <Tabs tabs={available} active={tab} onChange={setTab} counts={{ versions: versions.length }} format={c.format} />

        <div role="tabpanel" id={`pkg-panel-${tab}`} aria-labelledby={`pkg-tab-${tab}`} className="pkg-panel">
          {tab === 'readme' && <ReadmeTab c={c} q={info} />}
          {tab === 'versions' && (
            <VersionsTable
              c={c}
              newestId={versions[0]?.id}
              cached={cached}
              canDelete={canDelete}
              onDelete={askDelete}
              onDeleteAll={versions.length > 1 ? askDeleteAll : undefined}
              versionSearch={versionSearch}
              now={now}
            />
          )}
          {tab === 'files' && (c.format === 'docker' && c.image ? <LayersTable image={c.image} /> : <FilesTable c={c} now={now} />)}
          {tab === 'repositories' && <RepositoriesTab c={c} now={now} />}
          {tab === 'security' && <SecurityTab c={c} q={findings} />}
          {tab === 'dependents' && <DependentsTab c={c} />}
        </div>
      </Panel>

      <div className="pkg-layout__side">
        <VersionCard c={c} newest={newest} cached={cached} totalDownloads={totalDownloads} info={info.data} infoPending={info.isPending && !info.isError} findings={findings.data?.items} now={now} />
        {model && <ModelCard model={model} />}
        {c.format === 'mlflow' && <ModelScanPanel c={c} />}
        {c.format === 'maven' && <EmbeddedLibrariesPanel c={c} />}
        {c.format === 'huggingface' && <ModelLineagePanel componentId={c.id} />}
        <Panel title="Set me up" titleId="setup-title" className="pkg-setup">
          {repo.data ? (
            <ClientSetup
              targets={[{ ...repoClientTarget(repo.data), publishes: false }]}
              install={{
                namespace: c.namespace,
                name: c.name,
                version: c.version,
                model: model?.runtime,
                kind: typeof c.attributes?.kind === 'string' ? c.attributes.kind : undefined,
                gguf: isGGUF(c.attributes),
              }}
            />
          ) : repo.isError ? (
            <CodeBlock label="install command" lines={[{ text: c.install_command }]} />
          ) : (
            <p className="meta">Loading…</p>
          )}
        </Panel>
      </div>

      {scanned && <Toast onClose={() => setScanned(null)}>{scanned}</Toast>}
      {promoting && (
        <PromoteDialog
          c={c}
          label={label}
          onClose={() => setPromoting(false)}
          onMoved={(to) => {
            // The version left this repository: show where it went.
            invalidateBrowse();
            void navigate({ to: '/browse', search: { repo: to }, replace: true });
          }}
        />
      )}
      {deletingAll && (
        <ConfirmDialog
          title={`Delete ${label}?`}
          confirmLabel={`Delete ${versions.length} versions`}
          tone="danger"
          busy={removeAll.isPending}
          error={deleteAllError}
          typeToConfirm={c.name}
          onClose={() => setDeletingAll(false)}
          onConfirm={confirmDeleteAll}
        >
          <p>
            All {versions.length} versions of <strong>{label}</strong> in <strong>{c.repository}</strong> are deleted, and clients can no longer download any
            of them. Their files are released for compaction. This cannot be undone.
          </p>
        </ConfirmDialog>
      )}

      {toDelete && (
        <ConfirmDialog
          title={`Delete ${label}${hasVersion(toDelete.version) ? ` ${toDelete.version}` : ''}?`}
          confirmLabel="Delete version"
          tone="danger"
          busy={remove.isPending}
          error={remove.isError ? deleteMessage(remove.error, 'versions') : null}
          onClose={() => setToDelete(null)}
          onConfirm={confirmDelete}
        >
          <p>
            Clients will no longer be able to download it from <strong>{c.repository}</strong>. Its files are released for compaction. This cannot be
            undone.
          </p>
        </ConfirmDialog>
      )}
    </div>
  );
}

const TAB_LABEL: Record<BrowseTab, string> = {
  readme: 'Readme',
  versions: 'Versions',
  files: 'Files',
  repositories: 'Repositories',
  security: 'Vulnerabilities',
  dependents: 'Used by',
};

function Tabs({
  tabs,
  active,
  onChange,
  counts,
  format,
}: {
  tabs: BrowseTab[];
  active: BrowseTab;
  onChange: (t: BrowseTab) => void;
  counts: Partial<Record<BrowseTab, number>>;
  format: string;
}) {
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  const onKeyDown = (e: KeyboardEvent<HTMLButtonElement>, i: number) => {
    let next = -1;
    if (e.key === 'ArrowRight') next = (i + 1) % tabs.length;
    else if (e.key === 'ArrowLeft') next = (i - 1 + tabs.length) % tabs.length;
    else if (e.key === 'Home') next = 0;
    else if (e.key === 'End') next = tabs.length - 1;
    if (next < 0) return;
    e.preventDefault();
    onChange(tabs[next]!);
    refs.current[next]?.focus();
  };
  return (
    <div role="tablist" aria-label="Package details" className="pkg-tabs">
      {tabs.map((t, i) => (
        <button
          key={t}
          ref={(el) => {
            refs.current[i] = el;
          }}
          type="button"
          role="tab"
          id={`pkg-tab-${t}`}
          aria-selected={t === active}
          aria-controls={`pkg-panel-${t}`}
          tabIndex={t === active ? 0 : -1}
          className={t === active ? 'pkg-tabs__tab is-active' : 'pkg-tabs__tab'}
          onClick={() => onChange(t)}
          onKeyDown={(e) => onKeyDown(e, i)}
        >
          {t === 'files' && format === 'docker' ? 'Layers' : TAB_LABEL[t]}
          {counts[t] !== undefined && <span className="pkg-tabs__count"> {counts[t]}</span>}
        </button>
      ))}
    </div>
  );
}

/* ---------------------------------------------------------------- version card */

function vulnerabilities(c: ComponentDetail, findings: Finding[] | undefined): string {
  if (findings) {
    const open = findings.filter((f) => f.status === 'open' || f.status === 'assigned');
    if (!open.length) return 'No known vulnerabilities';
    const by = (s: string) => open.filter((f) => f.severity === s).length;
    return (['critical', 'high', 'medium', 'low'] as const)
      .map((s) => [s, by(s)] as const)
      .filter(([, n]) => n > 0)
      .map(([s, n]) => `${n} ${s}`)
      .join(' · ');
  }
  const s = c.scan;
  switch (s.state) {
    case 'pending':
      return 'Not scanned';
    case 'clean':
      return 'No known vulnerabilities';
    case 'quarantined':
      return 'Quarantined';
    case 'findings':
      return `${s.critical} critical · ${s.high} high · ${s.medium} medium · ${s.low} low`;
    case 'failed':
      return s.scan_error ? `Scan failed: ${s.scan_error}` : 'Scan failed';
    case 'unsupported':
      return unsupportedText(s.scan_error, c.format);
  }
}

function LicenseValue({ value }: { value: string }) {
  const href = /^https?:\/\//.test(value) ? safeHref(value) : null;
  return href ? (
    <a href={href} target="_blank" rel="noopener noreferrer nofollow">
      {value.replace(/^https?:\/\//, '')}
    </a>
  ) : (
    <>{value}</>
  );
}

interface VersionCardProps {
  c: ComponentDetail;
  newest: boolean;
  cached: boolean;
  totalDownloads: number;
  info: ComponentInfo | undefined;
  infoPending: boolean;
  findings: Finding[] | undefined;
  now: Date;
}

function VersionCard({ c, newest, cached, totalDownloads, info, infoPending, findings, now }: VersionCardProps) {
  const pending = <span className="meta">Reading the package…</span>;
  return (
    <Panel title="Version" titleId="version-card-title" className="version-card">
      <dl className="facts facts--stack">
        <Fact label="Version">
          {hasVersion(c.version) ? <span className="facts__mono">{c.version}</span> : <NotAvailable reason="no version" />}
          {newest && <span className="meta"> · newest</span>}
        </Fact>
        <Fact label={cached ? 'Cached' : 'Published'}>
          <time dateTime={c.published_at} title={dateTime(c.published_at)}>
            {relativeTime(c.published_at, now)}
          </time>
          {!cached && <span className="meta"> · {c.publisher.display_name}</span>}
        </Fact>
        <Fact label="Downloads">
          {formatCompact(c.download_count ?? 0)} this version
          <span className="meta"> · {formatCompact(Math.max(totalDownloads, c.download_count ?? 0))} in total</span>
        </Fact>
        <Fact label="Last downloaded">
          {c.last_downloaded_at ? (
            <time dateTime={c.last_downloaded_at} title={dateTime(c.last_downloaded_at)}>
              {relativeTime(c.last_downloaded_at, now)}
            </time>
          ) : (
            'Never'
          )}
        </Fact>
        {c.image ? (
          <Fact label="Compressed size">
            {c.image.size_bytes !== null ? formatBytes(c.image.size_bytes) : <NotAvailable reason="platform not cached" />}
            {c.image.platform && <span className="meta"> · {c.image.platform}</span>}
            {(c.image.platforms?.length ?? 0) > 1 && <span className="meta"> · {c.image.platforms!.length} platforms</span>}
          </Fact>
        ) : (
          <Fact label="Size">{formatBytes(c.size_bytes)}</Fact>
        )}
        <Fact label="Vulnerabilities">{vulnerabilities(c, findings)}</Fact>
        <Fact label="Licence">
          {infoPending
            ? pending
            : (info?.licenses.length ?? 0) > 0
              ? info!.licenses.map((l, i) => (
                  <span key={l}>
                    {i > 0 && ', '}
                    <LicenseValue value={l} />
                  </span>
                ))
              : c.license || 'Not declared'}
        </Fact>
        {info?.homepage && safeHref(info.homepage) && (
          <Fact label="Home page">
            <a href={safeHref(info.homepage)!} target="_blank" rel="noopener noreferrer nofollow" className="facts__break">
              {info.homepage.replace(/^https?:\/\//, '')}
            </a>
          </Fact>
        )}
        {c.digest && (
          <Fact label="Digest">
            <span className="facts__mono facts__copy">
              <span title={c.digest}>{shortDigest(c.digest)}</span>
              <CopyButton text={c.digest} label="Copy digest" />
            </span>
          </Fact>
        )}
        {c.base_image && <Fact label="Base image">{c.base_image}</Fact>}
        {c.source_url && (
          <Fact label="Source">
            {safeHref(c.source_url) ? (
              <a href={safeHref(c.source_url)!} target="_blank" rel="noreferrer noopener" className="facts__break">
                {c.source_url.replace(/^https?:\/\//, '')}
              </a>
            ) : (
              c.source_url
            )}
          </Fact>
        )}
      </dl>
      {info && info.keywords.length > 0 && (
        <div className="keywords" aria-label="Keywords">
          {info.keywords.map((k) => (
            <Pill key={k} tone="neutral">
              {k}
            </Pill>
          ))}
        </div>
      )}
    </Panel>
  );
}

/* ---------------------------------------------------------------- header */

/** The package's own icon when it has one (NuGet), else the format's logo. */
function PackageMark({ format, iconUrl }: { format: string; iconUrl?: string }) {
  const [failed, setFailed] = useState<string | null>(null);
  const src = iconUrl ? safeImageSrc(iconUrl) : null;
  return (
    <span className="pkg-head__mark">
      {src && failed !== src ? (
        <img className="pkg-head__icon" src={src} alt="" width={36} height={36} referrerPolicy="no-referrer" onError={() => setFailed(src)} />
      ) : (
        <FormatIcon format={format} size={32} />
      )}
    </span>
  );
}

/* ---------------------------------------------------------------- readme */

function ReadmeTab({ c, q }: { c: ComponentDetail; q: ReturnType<typeof useComponentInfo> }) {
  if (q.isError) {
    if (q.error instanceof ApiRequestError && q.error.status === 501) return <p className="meta">This server does not read package READMEs.</p>;
    return <ErrorNote what="the README" error={q.error} onRetry={() => void q.refetch()} />;
  }
  if (!q.data) return <p className="meta" aria-busy="true">Reading the README…</p>;
  const r = q.data.readme;
  if (!r) {
    return (
      <div className="readme-empty">
        <p>No README was published with this version.</p>
        {q.data.description && (
          <p className="meta">
            {c.format === 'maven' ? 'The POM describes it as: ' : 'Its description: '}
            {q.data.description}
          </p>
        )}
      </div>
    );
  }
  return (
    <article className="readme" aria-label="README">
      {r.format === 'markdown' ? <Markdown source={r.content} images={r.images} /> : <pre className="readme__text">{r.content}</pre>}
      <p className="meta readme__source">
        From {r.source}
        {r.truncated ? '; cut at 512 KiB' : ''}.
        {r.format === 'markdown' && q.data.readme_images === 'off' && ' Images hosted elsewhere are turned off on this server; their descriptions are shown instead.'}
      </p>
    </article>
  );
}

/* ---------------------------------------------------------------- tables */

function LoadMore({ q }: { q: { hasNextPage: boolean; isFetchingNextPage: boolean; fetchNextPage: () => unknown } }) {
  if (!q.hasNextPage) return null;
  return (
    <div className="pkg-more">
      <button type="button" className="button button--secondary button--sm" disabled={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>
        {q.isFetchingNextPage ? 'Loading…' : 'Load more'}
      </button>
    </div>
  );
}

interface VersionsTableProps {
  c: ComponentDetail;
  newestId: string | undefined;
  cached: boolean;
  canDelete: boolean;
  onDelete: (v: PublishedComponent) => void;
  /** Deletes the whole package; absent when it has one version. */
  onDeleteAll?: () => void;
  versionSearch: (v: string) => Record<string, string | undefined>;
  now: Date;
}

function VersionsTable({ c, newestId, cached, canDelete, onDelete, onDeleteAll, versionSearch, now }: VersionsTableProps) {
  const q = useComponentVersions(c.id);
  const rows = flatItems(q.data);
  const columns: Column<PublishedComponent>[] = [
    {
      key: 'version',
      header: 'Version',
      className: 'col-first',
      cell: (v) => (
        <span className="version-cell">
          <Link to="/browse" search={versionSearch(v.version)} className="link-strong" aria-current={v.id === c.id ? 'page' : undefined}>
            {hasVersion(v.version) ? v.version : <NotAvailable reason="no version" />}
          </Link>
          {v.id === newestId && <Pill tone="ok">Newest</Pill>}
        </span>
      ),
    },
    {
      key: 'when',
      priority: 3,
      header: cached ? 'Cached' : 'Published',
      className: 'meta',
      cell: (v) => (
        <time dateTime={v.published_at} title={dateTime(v.published_at)}>
          {relativeTime(v.published_at, now)}
        </time>
      ),
    },
    { key: 'size', priority: 3, header: 'Size', align: 'right', className: 'muted nowrap', cell: (v) => (v.size_bytes !== undefined ? formatBytes(v.size_bytes) : '') },
    { key: 'dl', priority: 2, header: 'Downloads', align: 'right', className: 'muted', cell: (v) => formatCompact(v.download_count ?? 0) },
    {
      key: 'sec',
      header: 'Security',
      cell: (v) => {
        const p = securityPill(v.scan);
        return <Pill tone={p.tone}>{p.label}</Pill>;
      },
    },
    {
      key: 'del',
      header: <span className="visually-hidden">Delete</span>,
      align: 'right',
      className: 'col-last',
      cell: (v) => (
        <button
          type="button"
          className="icon-button icon-button--sm"
          aria-label={`Delete version ${v.version || v.name}`}
          disabled={!canDelete}
          title={canDelete ? undefined : 'Needs delete rights on this repository'}
          onClick={() => onDelete(v)}
        >
          <IconTrash size={16} />
        </button>
      ),
    },
  ];
  if (q.isError) return <ErrorNote what="versions" error={q.error} onRetry={() => void q.refetch()} />;
  return (
    <div className="pkg-table">
      <DataTable caption="Versions" columns={columns} rows={rows} rowKey={(v) => v.id} busy={q.isFetching} minWidth={640} loading={q.isPending} empty={'No versions.'} />
      <LoadMore q={q} />
      {onDeleteAll && (
        <div className="pkg-more">
          <button
            type="button"
            className="button button--danger-outline button--sm"
            disabled={!canDelete}
            title={canDelete ? undefined : 'Needs delete rights on this repository'}
            onClick={onDeleteAll}
          >
            Delete package…
          </button>
        </div>
      )}
    </div>
  );
}

/** A docker image's config and layers, from its manifest, with their share of the image. */
function LayersTable({ image }: { image: ContainerImage }) {
  const rows = [...(image.config ? [{ ...image.config, config: true }] : []), ...image.layers.map((l) => ({ ...l, config: false }))];
  const biggest = Math.max(1, ...rows.map((r) => r.size_bytes));
  const columns: Column<(typeof rows)[number]>[] = [
    {
      key: 'digest',
      header: 'Layer',
      className: 'col-first',
      cell: (r) => (
        <div className="asset-path">
          <span className={r.config ? 'facts__copy' : 'facts__mono facts__copy'}>
            <span title={r.digest}>{r.config ? 'Image config' : shortDigest(r.digest)}</span>
            <CopyButton text={r.digest} label={`Copy digest ${r.digest}`} />
          </span>
          <span className="meta">{r.media_type}</span>
        </div>
      ),
    },
    {
      key: 'size',
      header: 'Compressed',
      align: 'right',
      className: 'col-last muted nowrap',
      cell: (r) => (
        <span className="asset-size">
          {formatBytes(r.size_bytes)}
          <span className="asset-size__bar" aria-hidden="true">
            <span style={{ width: `${(r.size_bytes / biggest) * 100}%` }} />
          </span>
        </span>
      ),
    },
  ];
  const layers = rows.length - (image.config ? 1 : 0);
  return (
    <>
      <div className="pkg-table">
        <DataTable
          caption="Layers"
          columns={columns}
          rows={rows}
          rowKey={(r) => r.digest}
          minWidth={420}
          empty={image.size_bytes === null ? 'No platform of this image has been pulled through this repository yet.' : 'No layers.'}
        />
      </div>
      {image.size_bytes !== null && (
        <p className="meta">
          {layers} {layers === 1 ? 'layer' : 'layers'}, {formatBytes(image.size_bytes)} compressed
          {image.platform && ` (${image.platform}${(image.platforms?.length ?? 0) > 1 ? `; ${image.platforms!.length} platforms` : ''})`}.
        </p>
      )}
    </>
  );
}

function FilesTable({ c, now }: { c: ComponentDetail; now: Date }) {
  const q = useComponentAssets(c.id);
  const [previewing, setPreviewing] = useState<string | null>(null);
  const rows = flatItems(q.data);
  const layers = c.format === 'docker';
  const biggest = Math.max(1, ...rows.map((a) => a.size_bytes));
  const columns: Column<Asset>[] = [
    {
      key: 'path',
      header: layers ? 'Layer or manifest' : 'File',
      className: 'col-first',
      cell: (a) => (
        <div className="asset-path">
          {a.download_url ? (
            <a href={downloadHref(a.download_url)} className="asset-path__link" download>
              <IconDownload size={14} className="inline-icon" />
              <span>{a.path}</span>
              <span className="visually-hidden"> (download)</span>
            </a>
          ) : (
            <span className="facts__mono">{a.path}</span>
          )}
          <span className="meta">
            {a.model_scan && scanVerdict(a.model_scan).unsafe && (
              <>
                <Pill tone="bad">Unsafe to load</Pill>{' '}
              </>
            )}
            {a.content_type}
            {!c.quarantined && previewable(a.path) && (
              <>
                {' · '}
                <button type="button" className="link-button" aria-label={`Preview ${a.path}`} onClick={() => setPreviewing(a.path)}>
                  Preview
                </button>
              </>
            )}
          </span>
        </div>
      ),
    },
    { key: 'kind', priority: 3, header: 'Kind', cell: (a) => <Pill tone={a.kind === 'content' ? 'info' : 'neutral'}>{a.kind === 'content' ? 'Content' : 'Metadata'}</Pill> },
    {
      key: 'size',
      priority: 2,
      header: 'Size',
      align: 'right',
      className: 'muted nowrap',
      cell: (a) =>
        layers ? (
          <span className="asset-size">
            {formatBytes(a.size_bytes)}
            <span className="asset-size__bar" aria-hidden="true">
              <span style={{ width: `${(a.size_bytes / biggest) * 100}%` }} />
            </span>
          </span>
        ) : (
          formatBytes(a.size_bytes)
        ),
    },
    {
      key: 'sha',
      priority: 2,
      header: 'SHA-256',
      cell: (a) => {
        const sha = a.checksums?.sha256 ? `sha256:${a.checksums.sha256}` : a.blob_digest;
        return (
          <span className="facts__mono facts__copy">
            <span title={sha}>{shortDigest(sha)}</span>
            <CopyButton text={sha.replace(/^sha256:/, '')} label={`Copy SHA-256 of ${a.path}`} />
          </span>
        );
      },
    },
    {
      key: 'last',
      priority: 3,
      header: 'Last downloaded',
      align: 'right',
      className: 'col-last meta',
      cell: (a) => (a.last_downloaded_at ? <Time value={a.last_downloaded_at} mode="relative" now={now} /> : 'Never'),
    },
  ];
  if (q.isError) return <ErrorNote what="files" error={q.error} onRetry={() => void q.refetch()} />;
  return (
    <div className="pkg-table">
      <DataTable caption={layers ? 'Layers' : 'Files'} columns={columns} rows={rows} rowKey={(a) => a.id} busy={q.isFetching} minWidth={760} loading={q.isPending} empty={'No files.'} />
      <LoadMore q={q} />
      {previewing && <DataPreviewDialog componentId={c.id} path={previewing} onClose={() => setPreviewing(null)} />}
    </div>
  );
}

/** Which repositories hold this exact version, and which groups serve it. */
function RepositoriesTab({ c, now }: { c: ComponentDetail; now: Date }) {
  const q = usePackageHolders(c.name);
  const all = useAllRepositories();
  if (q.isError) return <ErrorNote what="the repositories" error={q.error} onRetry={() => void q.refetch()} />;
  if (!q.data) return <p className="meta">Loading…</p>;
  const holders = q.data.items.filter((v) => v.format === c.format && (v.namespace ?? '') === (c.namespace ?? '') && v.version === c.version);
  const byName = new Map((all.data ?? []).map((r) => [r.name, r]));
  const names = new Set(holders.map((h) => h.repository));
  const groups = (all.data ?? []).filter((r) => r.type === 'group' && (r.config.group?.members ?? []).some((m) => names.has(m)));
  const columns: Column<PublishedComponent>[] = [
    {
      key: 'repo',
      header: 'Repository',
      className: 'col-first',
      cell: (h) => (
        <Link to="/browse" search={{ repo: h.repository, ns: h.namespace || undefined, name: h.name, version: h.version }} className="link-strong" aria-current={h.id === c.id ? 'page' : undefined}>
          {h.repository}
        </Link>
      ),
    },
    {
      key: 'type',
      priority: 2,
      header: 'Type',
      cell: (h) => {
        const r = byName.get(h.repository);
        return r ? <Pill tone={TYPE_META[r.type].tone}>{TYPE_META[r.type].label}</Pill> : null;
      },
    },
    {
      key: 'when',
      priority: 3,
      header: 'Published or cached',
      className: 'meta',
      cell: (h) => <Time value={h.published_at} mode="relative" now={now} />,
    },
    { key: 'dl', priority: 2, header: 'Downloads', align: 'right', className: 'col-last muted', cell: (h) => formatCompact(h.download_count ?? 0) },
  ];
  return (
    <>
      <DataTable caption="Repositories with this version" columns={columns} rows={holders} rowKey={(h) => h.id} minWidth={520} empty="Only this repository has it." />
      {groups.length > 0 && (
        <p className="meta">
          Also served through {groups.length === 1 ? 'the group' : 'the groups'}{' '}
          {groups.map((g, i) => (
            <span key={g.name}>
              {i > 0 && ', '}
              <Link to="/browse" search={{ repo: g.name }}>
                {g.name}
              </Link>
            </span>
          ))}
          .
        </p>
      )}
    </>
  );
}

const SEVERITY_TONE = { critical: 'bad', high: 'warn', medium: 'warn', low: 'neutral', unknown: 'neutral' } as const;

/** The Vulnerabilities tab: the findings, or why there are none to list. */
/** The blast radius of a version: the images that contain it and who downloaded it. */
function DependentsTab({ c }: { c: ComponentDetail }) {
  const q = useComponentDependents(c.id, true);
  const now = useNow();
  if (q.isPending) return <Loading label="Looking for the images that contain it…" />;
  if (q.isError) return <ErrorNote what="the images that contain it" error={q.error} onRetry={() => void q.refetch()} />;
  const d = q.data;
  if (!d) return <EmptyState title="Not available">This server cannot tell which images contain a package.</EmptyState>;
  const pulls = d.pulls;
  return (
    <div className="dependents">
      <p className="meta">
        {d.items.length === 0
          ? `No image contains ${componentName(c)} ${c.version}`
          : `${d.items.length}${d.truncated ? '+' : ''} image${d.items.length === 1 ? '' : 's'} contain ${componentName(c)} ${c.version}`}
        {` · searched ${formatCompact(d.sbom_images)} image SBOM${d.sbom_images === 1 ? '' : 's'} and the image scanner's findings`}
      </p>
      {d.items.length > 0 && (
        <DataTable
          caption="Images that contain it"
          rows={d.items}
          rowKey={(r) => r.component_id}
          columns={[
            {
              key: 'image',
              header: 'Image',
              cell: (r) => (
                <Link to="/browse" search={{ repo: r.repository, ns: r.namespace || undefined, name: r.name, version: r.version }}>
                  {r.namespace ? `${r.namespace}/${r.name}` : r.name}:{r.version}
                </Link>
              ),
            },
            { key: 'repository', header: 'Repository', cell: (r) => r.repository },
            {
              key: 'sources',
              header: 'Found in',
              cell: (r) =>
                r.sources.map((s) => (
                  <Pill key={s} tone="neutral">
                    {s === 'sbom' ? 'SBOM' : 'Findings'}
                  </Pill>
                )),
            },
          ]}
        />
      )}
      {pulls && (
        <>
          <h3 className="dependents__title">Downloads, last {pulls.window_days} days</h3>
          <p className="meta">
            {pulls.pulls === 0
              ? 'Nobody downloaded this version.'
              : `${formatCompact(pulls.pulls)} downloads by ${formatCompact(pulls.clients)} client${pulls.clients === 1 ? '' : 's'}.`}
          </p>
          {pulls.items.length > 0 && (
            <DataTable
              caption="Who downloaded it"
              rows={pulls.items}
              rowKey={(r) => `${r.label}|${r.address}|${r.agent}`}
              columns={[
                { key: 'who', header: 'Who', cell: (r) => r.label },
                { key: 'agent', header: 'Client', cell: (r) => r.agent },
                { key: 'pulls', header: 'Downloads', cell: (r) => formatCompact(r.pulls) },
                { key: 'last', header: 'Last', cell: (r) => <Time value={r.last_at} mode="relative" now={now} /> },
              ]}
            />
          )}
        </>
      )}
    </div>
  );
}

function SecurityTab({ c, q }: { c: ComponentDetail; q: ReturnType<typeof useComponentFindings> }) {
  const canRescan = usePermissions().can('write', 'system', 'security');
  if (q.isPending) return <Loading label="Loading vulnerabilities…" />;
  if (q.isError) return <ErrorNote what="the vulnerabilities" error={q.error} onRetry={() => void q.refetch()} />;
  if (q.data) return <FindingsTable items={q.data.items} />;
  const rescan = canRescan ? (
    <Link to="/vulnerabilities" className="button button--secondary button--sm">
      Rescan on Vulnerabilities
    </Link>
  ) : undefined;
  switch (c.scan.state) {
    case 'pending':
      return (
        <EmptyState title="Not scanned yet" action={rescan}>
          Packages are checked against the advisory database when they arrive and again on every daily rescan.
        </EmptyState>
      );
    case 'unsupported':
      return (
        <EmptyState title={unsupportedText(c.scan.scan_error, c.format)}>
          {c.format === 'docker'
            ? 'Images are scanned when the server has an image scanner (Trivy) configured.'
            : 'No advisory database covers these packages, so they cannot be checked for known vulnerabilities.'}
        </EmptyState>
      );
    case 'failed':
      return (
        <EmptyState title="The last scan failed" action={rescan}>
          {c.scan.scan_error ? cleanServerMessage(c.scan.scan_error) : 'The scanner did not finish; the next rescan tries again.'}
        </EmptyState>
      );
    default:
      return <EmptyState title="This server does not scan packages">Vulnerability scanning is not available on this server.</EmptyState>;
  }
}

function FindingsTable({ items }: { items: Finding[] }) {
  const columns: Column<Finding>[] = [
    {
      key: 'id',
      header: 'Advisory',
      className: 'col-first',
      cell: (f) => (
        <div className="asset-path">
          <span className="link-strong">{f.advisory_id}</span>
          <span className="meta">{f.title && <MarkdownInline source={f.title} />}</span>
        </div>
      ),
    },
    { key: 'sev', header: 'Severity', cell: (f) => <Pill tone={SEVERITY_TONE[f.severity as keyof typeof SEVERITY_TONE] ?? 'neutral'}>{f.severity}</Pill> },
    {
      key: 'pkg',
      priority: 2,
      header: 'In',
      className: 'muted',
      cell: (f) =>
        f.image ? (
          <div className="asset-path">
            <span>{packageAt(f)}</span>
            <span className="meta">{imageWhere(f)}</span>
          </div>
        ) : (
          packageAt(f)
        ),
    },
    { key: 'fix', header: 'Fixed in', className: 'muted', cell: (f) => f.fixed_in ?? 'No fix yet' },
    { key: 'status', priority: 3, header: 'Status', className: 'col-last muted', cell: (f) => f.status },
  ];
  return <DataTable caption="Vulnerabilities" columns={columns} rows={items} rowKey={(f) => f.id} minWidth={720} empty="No known vulnerabilities." />;
}
