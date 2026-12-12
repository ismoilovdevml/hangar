import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useId, useState, type FormEvent } from "react";
import { apiFetch } from "../../api/client";
import { isMissingEndpoint, useCanSystem } from "../../api/ops";
import type { components } from "../../api/schema";
import { ConfirmDialog } from "../../components/ConfirmDialog";
import { Dialog } from "../../components/Dialog";
import { ErrorNote } from "../../components/ErrorNote";
import { IconPlus } from "../../components/icons";
import { Panel } from "../../components/Panel";
import { Pill } from "../../components/Pill";
import { ErrorMessage } from "../../components/States";
import { Time } from "../../components/Time";
import { errorText } from "../../lib/apiError";
import { formatCompact, formatDuration } from "../../lib/format";
import { useNow } from "../../lib/useNow";
import { Field, ListInput } from "../settings/controls";

type Target = components["schemas"]["ReplicationTarget"];
type TargetInput = components["schemas"]["ReplicationTargetInput"];

const KEY = ["replication", "targets"] as const;

const STATE: Record<
  Target["state"],
  { label: string; tone: "ok" | "warn" | "bad" | "neutral" }
> = {
  in_sync: { label: "In sync", tone: "ok" },
  lagging: { label: "Catching up", tone: "warn" },
  failing: { label: "Failing", tone: "bad" },
  disabled: { label: "Disabled", tone: "neutral" },
};

function useTargets() {
  return useQuery({
    queryKey: KEY,
    retry: false,
    refetchInterval: 30_000,
    queryFn: ({ signal }) =>
      apiFetch<{ items: Target[] }>("/replication/targets", { signal }),
  });
}

function useTargetMutation<A, R>(fn: (a: A) => Promise<R>) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: fn,
    onSettled: () => void qc.invalidateQueries({ queryKey: KEY }),
  });
}

/**
 * Replication targets: other Hangar servers (an edge site, a disaster
 * recovery copy) the versions of matching hosted repositories are sent to.
 */
export function ReplicationPanel() {
  const canAdmin = useCanSystem("cluster", "admin");
  const q = useTargets();
  const now = useNow(30_000);
  const [adding, setAdding] = useState(false);
  const [deleting, setDeleting] = useState<Target | null>(null);
  const sync = useTargetMutation((name: string) =>
    apiFetch<{ sent: number }>(
      `/replication/targets/${encodeURIComponent(name)}/sync`,
      { method: "POST" },
    ),
  );
  const del = useTargetMutation((name: string) =>
    apiFetch<void>(`/replication/targets/${encodeURIComponent(name)}`, {
      method: "DELETE",
    }),
  );
  if (q.isError && isMissingEndpoint(q.error)) return null;
  const items = q.data?.items ?? [];

  return (
    <Panel
      title="Replication"
      titleId="replication-title"
      action={
        canAdmin && (
          <button
            type="button"
            className="button button--secondary button--sm"
            onClick={() => setAdding(true)}
          >
            <IconPlus size={14} /> Add target
          </button>
        )
      }
    >
      {q.isError ? (
        <ErrorNote
          what="replication targets"
          error={q.error}
          privilege="system:cluster:read"
          onRetry={() => void q.refetch()}
        />
      ) : items.length === 0 ? (
        <p className="meta">
          {q.isPending
            ? "Loading…"
            : "No targets. A target is another Hangar (an edge site or a disaster recovery copy) that receives every version published to the hosted repositories you choose, within a minute."}
        </p>
      ) : (
        <ul className="replication-list" aria-label="Replication targets">
          {items.map((t) => (
            <li key={t.id} className="replication-target">
              <div className="replication-target__head">
                <strong>{t.name}</strong>
                <Pill tone={STATE[t.state].tone}>{STATE[t.state].label}</Pill>
                <Pill tone="neutral">
                  {t.kind === "dr" ? "Disaster recovery" : "Edge"}
                </Pill>
                <span className="meta mono">{t.url}</span>
              </div>
              <p className="meta">
                {t.repositories.join(", ")} · {formatCompact(t.objects_today)}{" "}
                sent today
                {t.pending > 0 && ` · ${formatCompact(t.pending)} waiting`}
                {t.pending > 0 && t.lag_seconds
                  ? `, oldest ${formatDuration(t.lag_seconds * 1000)}`
                  : ""}
                {t.last_success_at && (
                  <>
                    {" · last sync "}
                    <Time value={t.last_success_at} mode="relative" now={now} />
                  </>
                )}
              </p>
              {t.last_error && (
                <p className="replication-target__error" role="note">
                  {t.last_error}
                  {t.retry_at && (
                    <>
                      {" · retrying "}
                      <Time value={t.retry_at} mode="relative" now={now} />
                    </>
                  )}
                </p>
              )}
              {canAdmin && (
                <span className="row-actions">
                  <button
                    type="button"
                    className="button button--secondary button--sm"
                    aria-label={`Sync ${t.name} now`}
                    disabled={sync.isPending}
                    onClick={() => sync.mutate(t.name)}
                  >
                    Sync now
                  </button>
                  <button
                    type="button"
                    className="button button--ghost-danger button--sm"
                    aria-label={`Delete ${t.name}`}
                    onClick={() => setDeleting(t)}
                  >
                    Delete
                  </button>
                </span>
              )}
            </li>
          ))}
        </ul>
      )}
      <ErrorMessage
        error={sync.error}
        message={
          sync.error
            ? errorText(sync.error, { action: "sync the target" })
            : undefined
        }
      />
      {adding && <TargetDialog onClose={() => setAdding(false)} />}
      {deleting && (
        <ConfirmDialog
          title={`Delete replication target ${deleting.name}?`}
          confirmLabel="Delete target"
          tone="danger"
          busy={del.isPending}
          error={
            del.error
              ? errorText(del.error, { action: "delete the target" })
              : null
          }
          onClose={() => {
            setDeleting(null);
            del.reset();
          }}
          onConfirm={() =>
            del.mutate(deleting.name, { onSuccess: () => setDeleting(null) })
          }
        >
          <p>New versions stop going to it. It keeps what it received.</p>
        </ConfirmDialog>
      )}
    </Panel>
  );
}

function TargetDialog({ onClose }: { onClose: () => void }) {
  const id = useId();
  const [form, setForm] = useState({
    name: "",
    url: "",
    kind: "edge" as TargetInput["kind"],
    repositories: [] as string[],
    token: "",
  });
  const [errors, setErrors] = useState<Record<string, string>>({});
  const create = useTargetMutation((body: TargetInput) =>
    apiFetch<Target>("/replication/targets", { method: "POST", body }),
  );
  const set = <K extends keyof typeof form>(k: K, v: (typeof form)[K]) =>
    setForm((f) => ({ ...f, [k]: v }));

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const found: Record<string, string> = {};
    if (!/^[a-z0-9][a-z0-9-]{1,62}$/.test(form.name))
      found.name = "Lower-case letters, digits and dashes";
    if (!/^https?:\/\/[^\s/@]+/.test(form.url.trim()))
      found.url =
        "The other Hangar’s address, such as https://hangar-edge.example.com";
    if (form.repositories.length === 0)
      found.repositories =
        "Add a hosted repository name or a pattern such as docker-*";
    if (!form.token.trim())
      found.token =
        "A token of the other Hangar with write on these repositories";
    setErrors(found);
    if (Object.keys(found).length) return;
    create.mutate(
      { ...form, enabled: true, url: form.url.trim(), token: form.token.trim() },
      { onSuccess: onClose },
    );
  };

  return (
    <Dialog
      title="Add replication target"
      onClose={onClose}
      dismissible={!create.isPending}
    >
      <form className="dialog-form" onSubmit={submit} noValidate>
        <div className="form-grid">
          <Field id={`${id}-name`} label="Name" error={errors.name}>
            {(p) => (
              <input
                {...p}
                className="input input--mono"
                placeholder="edge-tashkent"
                value={form.name}
                onChange={(e) => set("name", e.target.value.trim())}
              />
            )}
          </Field>
          <Field
            id={`${id}-kind`}
            label="Kind"
            hint="Edge: a site close to its users. DR: a copy to restore from"
          >
            {(p) => (
              <select
                {...p}
                className="input"
                value={form.kind}
                onChange={(e) =>
                  set("kind", e.target.value as TargetInput["kind"])
                }
              >
                <option value="edge">Edge</option>
                <option value="dr">Disaster recovery</option>
              </select>
            )}
          </Field>
          <Field id={`${id}-url`} label="Hangar URL" wide error={errors.url}>
            {(p) => (
              <input
                {...p}
                className="input input--mono"
                placeholder="https://hangar-edge.example.com"
                value={form.url}
                onChange={(e) => set("url", e.target.value)}
              />
            )}
          </Field>
          <Field
            id={`${id}-repos`}
            label="Hosted repositories"
            wide
            error={errors.repositories}
            hint="Names or patterns. The other Hangar needs a hosted repository of the same name and format for each"
          >
            {(p) => (
              <ListInput
                id={p.id}
                values={form.repositories}
                onChange={(v) => set("repositories", v)}
                placeholder="docker-*"
                invalid={!!p["aria-invalid"]}
                describedBy={p["aria-describedby"]}
                itemLabel="repository pattern"
              />
            )}
          </Field>
          <Field
            id={`${id}-token`}
            label="Token"
            wide
            error={errors.token}
            hint="Stored sealed; it is never shown again"
          >
            {(p) => (
              <input
                {...p}
                className="input input--mono"
                type="password"
                autoComplete="off"
                value={form.token}
                onChange={(e) => set("token", e.target.value)}
              />
            )}
          </Field>
        </div>
        <ErrorMessage
          error={create.error}
          message={
            create.error
              ? errorText(create.error, { action: "add the target" })
              : undefined
          }
        />
        <div className="dialog-actions">
          <button
            type="button"
            className="button button--secondary"
            onClick={onClose}
            disabled={create.isPending}
          >
            Cancel
          </button>
          <button
            type="submit"
            className="button button--primary"
            disabled={create.isPending}
          >
            Add target
          </button>
        </div>
      </form>
    </Dialog>
  );
}
