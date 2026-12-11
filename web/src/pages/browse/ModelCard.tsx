import { Panel } from '../../components/Panel';
import { formatBytes, formatCompact } from '../../lib/format';
import { RUNTIME_LABEL, type ModelInfo } from '../../lib/models';
import { Fact } from './AssetDetail';

const FORMAT_LABEL: Record<string, string> = { gguf: 'GGUF', safetensors: 'safetensors' };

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
      </dl>
    </Panel>
  );
}
