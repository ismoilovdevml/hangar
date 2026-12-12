import { Link } from '@tanstack/react-router';
import { useComponentLineage } from '../../api/catalog';
import type { LineageModel } from '../../api/types';
import { Panel } from '../../components/Panel';

const RELATION: Record<string, string> = {
  finetune: 'Fine-tuned from',
  quantized: 'Quantized from',
  adapter: 'Adapter of',
  merge: 'Merged from',
};

const DERIVED: Record<string, string> = {
  finetune: 'fine-tune',
  quantized: 'quantization',
  adapter: 'adapter',
  merge: 'merge',
};

/** How many derived models are listed before "and N more". */
const SHOWN = 8;

const modelName = (m: { namespace?: string; name: string }) => (m.namespace ? `${m.namespace}/${m.name}` : m.name);

function ModelLink({ m }: { m: LineageModel }) {
  return (
    <Link to="/browse" search={{ repo: m.repository, ns: m.namespace || undefined, name: m.name, version: m.version }}>
      {modelName(m)}
    </Link>
  );
}

/**
 * Where a Hugging Face model comes from and what was made from it, from
 * model cards: its base models (with Hangar's copies of them) and the models
 * in readable repositories whose card names it as their base.
 */
export function ModelLineagePanel({ componentId }: { componentId: string }) {
  const q = useComponentLineage(componentId, true);
  const l = q.data;
  if (!l || (l.bases.length === 0 && l.derivatives.length === 0)) return null;
  const shown = l.derivatives.slice(0, SHOWN);
  const more = l.derivatives.length - shown.length;
  return (
    <Panel title="Lineage" titleId="model-lineage-title" className="model-lineage">
      {l.bases.length > 0 && (
        <ul className="model-lineage__list" aria-label="Base models">
          {l.bases.map((b) => (
            <li key={b.name}>
              <span className="meta">{RELATION[b.relation ?? ''] ?? 'Based on'}</span>{' '}
              {b.models.length > 0 ? <ModelLink m={b.models[0]!} /> : <span className="mono">{b.name}</span>}
              {b.models.length === 0 && <span className="meta"> · not in Hangar</span>}
            </li>
          ))}
        </ul>
      )}
      {l.derivatives.length > 0 && (
        <>
          <h3 className="model-lineage__title">
            Derived models{' '}
            <span className="meta">
              {l.derivatives.length}
              {l.more ? '+' : ''}
            </span>
          </h3>
          <ul className="model-lineage__list" aria-label="Derived models">
            {shown.map((d) => (
              <li key={d.component_id}>
                <ModelLink m={d} />
                {d.relation && <span className="meta"> · {DERIVED[d.relation] ?? d.relation}</span>}
                <span className="meta"> · {d.repository}</span>
              </li>
            ))}
            {more > 0 && <li className="meta">and {more} more</li>}
          </ul>
        </>
      )}
    </Panel>
  );
}
