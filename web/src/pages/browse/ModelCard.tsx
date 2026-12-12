import { Panel } from '../../components/Panel';
import { formatBytes, formatCompact } from '../../lib/format';
import { RUNTIME_LABEL, type ModelInfo } from '../../lib/models';
import { Fact } from './AssetDetail';

const FORMAT_LABEL: Record<string, string> = { gguf: 'GGUF', safetensors: 'safetensors' };

/** Common GPU memory sizes, with examples, smallest first. */
const GPUS: [number, string][] = [
  [8, '8 GB GPU (RTX 4060)'],
  [16, '16 GB GPU (T4, RTX 4080)'],
  [24, '24 GB GPU (L4, RTX 4090)'],
  [48, '48 GB GPU (L40S, A6000)'],
  [80, '80 GB GPU (A100, H100)'],
];

/**
 * About how much GPU memory loading the weights takes: their size plus a
 * fifth for the runtime and a short context. A long context needs more,
 * for its KV cache.
 */
export function gpuMemory(weights: number): string {
  const gib = (weights * 1.2) / 1024 ** 3;
  const fits = GPUS.find(([gb]) => gib <= gb * 0.93);
  const need = gib < 1 ? `${Math.max(1, Math.ceil(gib * 1024))} MiB` : `${gib < 10 ? gib.toFixed(1) : Math.ceil(gib).toString()} GiB`;
  return `About ${need} with a short context${fits ? `; fits one ${fits[1]}` : '; needs several GPUs'}`;
}

/** The model facts of one version: layout, format, size and how it was trained and quantized. */
export function ModelCard({ model: m }: { model: ModelInfo }) {
  const arch = [m.architecture, m.family && m.family !== m.architecture ? m.family : ''].filter(Boolean).join(' · ');
  return (
    <Panel title="Model" titleId="model-card-title" className="model-card">
      <dl className="facts facts--stack">
        {m.name && <Fact label="Name">{m.name}</Fact>}
        <Fact label="Layout">{RUNTIME_LABEL[m.runtime] ?? m.runtime}</Fact>
        {m.task && <Fact label="Task">{m.task}</Fact>}
        {m.library && <Fact label="Library">{m.library}</Fact>}
        {m.gated && <Fact label="Access">Gated on the Hub ({m.gated === 'true' ? 'approval' : m.gated})</Fact>}
        {m.format && <Fact label="Format">{FORMAT_LABEL[m.format] ?? m.format}</Fact>}
        {arch && <Fact label="Architecture">{arch}</Fact>}
        {m.parameters && <Fact label="Parameters">{m.parameters}</Fact>}
        {(m.quantization || m.precision) && <Fact label={m.quantization ? 'Quantization' : 'Precision'}>{m.quantization ?? m.precision}</Fact>}
        {m.context_length !== undefined && <Fact label="Context">{formatCompact(m.context_length)} tokens</Fact>}
        {m.weights_bytes !== undefined && (
          <Fact label="Weights">
            {formatBytes(m.weights_bytes)}
            {(m.weight_files ?? 0) > 1 && <span className="meta"> · {m.weight_files} files</span>}
          </Fact>
        )}
        {m.weights_bytes !== undefined && m.weights_bytes > 0 && <Fact label="GPU memory">{gpuMemory(m.weights_bytes)}</Fact>}
      </dl>
    </Panel>
  );
}
