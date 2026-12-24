import { Link } from '@tanstack/react-router';
import { versionText } from '../../lib/format';
import { LEVEL_TONE, useSystemHealth } from '../../api/health';
import { useSystemStatus } from '../../api/hooks';
import { useCanSystem } from '../../api/ops';
import type { DependencyStatus, SecurityIntegrations, SystemStatusDetail } from '../../api/opsTypes';
import { CopyButton } from '../../components/CopyButton';
import { DataTable, type Column } from '../../components/DataTable';
import { ErrorNote } from '../../components/ErrorNote';
import { NotAvailable } from '../../components/NotAvailable';
import { Panel } from '../../components/Panel';
import { StatusDot } from '../../components/Pill';
import { DOCS } from '../../lib/docs';
import { dependencyLabel, formatUptime, hostOf } from '../../lib/system';
import { Time } from '../../components/Time';

const STATE_LABEL = { ok: 'Operational', degraded: 'Degraded', down: 'Down', unknown: 'Unknown' } as const;
const LEVEL_LABEL = { healthy: 'Healthy', degraded: 'Degraded', down: 'Down' } as const;
/** Always listed; the other checks only while they fail (System status lists them all). */
const CORE_DEPENDENCIES = new Set(['database', 'blobstore', 'blobstores', 'eventbus']);

function Endpoint({ label, value, hint }: { label: string; value?: string; hint?: string }) {
  return (
    <div className="endpoint">
      <dt>{label}</dt>
      <dd>
        {value ? (
          <>
            <code className="endpoint__value">{value}</code>
            <CopyButton text={value} label={`Copy ${label.toLowerCase()}`} />
          </>
        ) : (
          <span className="meta">{hint ?? 'Not reported by this server'}</span>
        )}
      </dd>
    </div>
  );
}

/** Where the configuration lives: the server reads it at start-up and does not expose it over the API. */
function ConfigPanel() {
  return (
    <Panel title="Configuration" titleId="config-title">
      <p className="meta">
        Hangar reads <code className="inline-code">hangar.yaml</code> and <code className="inline-code">HANGAR_*</code> environment variables when it
        starts; change them on the host and restart. Sign-in and outbound proxies are edited under Settings.{' '}
        <a href={DOCS.configuration} target="_blank" rel="noreferrer">
          Configuration reference
        </a>
      </p>
    </Panel>
  );
}

function OnOff({ on }: { on: boolean }) {
  return <StatusDot tone={on ? 'ok' : 'neutral'} label={on ? 'On' : 'Off'} />;
}

/**
 * Kerberos sign-in, the audit forwarder to a SIEM and Vault, as this node
 * started with them (hangar.yaml). Shown to system:settings:admin, the only
 * callers the server reports them to.
 */
function IntegrationsPanel({ integrations: i }: { integrations: SecurityIntegrations }) {
  const { kerberos: k, syslog: s, vault: v } = i;
  return (
    <section className="system-integrations" aria-labelledby="integrations-title">
      <h2 className="section-label" id="integrations-title">
        Security integrations
      </h2>
      <div className="system-grid system-grid--3">
        <Panel title="Kerberos sign-in" titleId="kerberos-title">
          <dl className="facts facts--stack">
            <div>
              <dt>State</dt>
              <dd>
                <OnOff on={k.enabled} />
              </dd>
            </div>
            {k.enabled && (
              <>
                <div>
                  <dt>Service principal</dt>
                  <dd className="facts__mono">{k.service_principal || <span className="meta">From the ticket</span>}</dd>
                </div>
                <div>
                  <dt>Realms</dt>
                  <dd>{k.realms.length ? k.realms.join(', ') : <span className="meta">Any the keytab trusts</span>}</dd>
                </div>
              </>
            )}
          </dl>
          {!k.enabled && <p className="meta">Set auth.kerberos to let domain-joined browsers sign in with their ticket.</p>}
        </Panel>
        <Panel title="Audit events to a SIEM" titleId="syslog-title">
          <dl className="facts facts--stack">
            <div>
              <dt>State</dt>
              <dd>
                <OnOff on={s.enabled} />
              </dd>
            </div>
            {s.enabled && (
              <>
                <div>
                  <dt>Receiver</dt>
                  <dd className="facts__mono">
                    {s.address}
                    {s.protocol && <span className="meta"> · {s.protocol.toUpperCase()}</span>}
                  </dd>
                </div>
                <div>
                  <dt>Since this node started</dt>
                  <dd>
                    {s.sent.toLocaleString('en-US')} sent
                    {s.dropped > 0 ? (
                      <span className="system-integrations__warn">
                        {' · '}
                        {s.dropped.toLocaleString('en-US')} dropped: the queue was full and the SIEM missed them (the audit log has them)
                      </span>
                    ) : (
                      <span className="meta"> · none dropped</span>
                    )}
                  </dd>
                </div>
              </>
            )}
          </dl>
          {!s.enabled && <p className="meta">Set audit.syslog.address to forward every audit event as it is recorded.</p>}
        </Panel>
        <Panel title="Vault" titleId="vault-title">
          <dl className="facts facts--stack">
            <div>
              <dt>State</dt>
              <dd>
                <OnOff on={v.enabled} />
              </dd>
            </div>
            {v.enabled && (
              <>
                <div>
                  <dt>Address</dt>
                  <dd className="facts__mono">{v.address}</dd>
                </div>
                <div>
                  <dt>Sign-in</dt>
                  <dd>{v.auth_method ?? 'token'}</dd>
                </div>
                <div>
                  <dt>Settings read</dt>
                  <dd>
                    {v.settings}
                    {v.read_at && (
                      <span className="meta">
                        {' · '}
                        <Time value={v.read_at} mode="relative" inline />
                      </span>
                    )}
                  </dd>
                </div>
              </>
            )}
          </dl>
          {v.enabled ? (
            <p className="meta">Read when the server starts; a failed read stops the start.</p>
          ) : (
            <p className="meta">Set vault.address to read secrets such as database.url from Vault at start.</p>
          )}
        </Panel>
      </div>
    </section>
  );
}

/**
 * System → About: version, addresses, dependency health and where the
 * configuration lives. Everything here comes from GET /system/status, which
 * every signed-in user may read; node details are on the Nodes tab.
 */
export function SystemAboutPage() {
  const status = useSystemStatus();
  const health = useSystemHealth();
  const canReadSettings = useCanSystem('settings', 'read');
  const canReadNodes = useCanSystem('cluster', 'read');
  const sys = status.data as SystemStatusDetail | undefined;

  const baseUrl = sys?.base_url || undefined;
  const registryHost = sys?.registry_host ?? hostOf(baseUrl);

  const depColumns: Column<DependencyStatus>[] = [
    { key: 'name', header: 'Dependency', className: 'col-first', cell: (d) => <strong>{dependencyLabel(d.name)}</strong> },
    {
      key: 'status',
      header: 'Status',
      className: 'nowrap',
      cell: (d) => {
        // The level (degraded or down) is in the health problems; the dependency only says ok or fail.
        const level = d.status === 'ok' ? 'healthy' : (health.problems.find((p) => p.name === d.name)?.status ?? 'down');
        return <StatusDot tone={LEVEL_TONE[level]} label={LEVEL_LABEL[level]} />;
      },
    },
    { key: 'latency', priority: 3, header: 'Latency', align: 'right', className: 'muted nowrap', cell: (d) => `${d.latency_ms} ms` },
    { key: 'error', header: 'Error', className: 'muted col-last', cell: (d) => d.error ?? '' },
  ];


  return (
    <>
      {status.isError ? (
        <ErrorNote what="system status" error={status.error} onRetry={() => void status.refetch()} />
      ) : (
        <Panel className="system-status" aria-label="System status" aria-busy={status.isPending || undefined}>
          {sys ? (
            <>
              <div className="system-status__state">
                <StatusDot tone={health.tone} halo={health.tone !== 'neutral'} label={<strong>{STATE_LABEL[health.state]}</strong>} />
                <span className="meta">{health.text}</span>
              </div>
              <dl className="facts">
                <div>
                  <dt>Instance</dt>
                  <dd>{sys.instance_name}</dd>
                </div>
                <div>
                  <dt>Version</dt>
                  <dd>
                    {versionText(sys.version)}
                    {sys.build?.commit && <span className="meta"> · {sys.build.commit.slice(0, 12)}</span>}
                  </dd>
                </div>
                <div>
                  <dt>Built</dt>
                  <dd>
                    {sys.build?.date ? <Time value={sys.build.date} /> : <NotAvailable />}
                    {sys.build?.go_version && <span className="meta"> · {sys.build.go_version}</span>}
                  </dd>
                </div>
                <div>
                  <dt>Uptime</dt>
                  <dd>{sys.uptime_seconds !== undefined ? formatUptime(sys.uptime_seconds) : <NotAvailable />}</dd>
                </div>
                <div>
                  <dt>Nodes</dt>
                  <dd>
                    {sys.nodes_up} of {sys.nodes_total} up
                    {canReadNodes && (
                      <>
                        {' · '}
                        <Link to="/system/nodes">Nodes</Link>
                      </>
                    )}
                  </dd>
                </div>
                <div>
                  <dt>Web UI</dt>
                  <dd>{sys.web_ui === undefined ? <NotAvailable /> : sys.web_ui ? 'Embedded in the binary' : 'Served separately'}</dd>
                </div>
              </dl>
            </>
          ) : (
            <p className="meta">Checking system status…</p>
          )}
        </Panel>
      )}

      <div className="system-grid">
        <Panel title="Endpoints" titleId="endpoints-title">
          <dl className="endpoints">
            <Endpoint label="Base URL" value={baseUrl} hint={sys ? 'Not set: clients use the address they reached' : undefined} />
            <Endpoint label="Registry host" value={registryHost} hint="Derived from the base URL" />
            <Endpoint label="API" value={baseUrl ? `${baseUrl}/api/v1` : undefined} />
          </dl>
          <p className="meta">Docker clients log in to the registry host; every other format uses the base URL.</p>
        </Panel>

        <Panel flush title="Dependencies" titleId="deps-title">
          <DataTable
            caption="Dependency health"
            columns={depColumns}
            rows={(sys?.dependencies ?? []).filter((d) => CORE_DEPENDENCIES.has(d.name) || d.status !== 'ok')}
            rowKey={(d) => d.name}
            minWidth={460}
            loading={status.isPending} empty={'This server reports no dependency checks.'}
          />
        </Panel>
      </div>


      {sys?.integrations && <IntegrationsPanel integrations={sys.integrations} />}

      {canReadSettings && <ConfigPanel />}
    </>
  );
}
