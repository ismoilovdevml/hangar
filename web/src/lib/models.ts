import type { ComponentDetail } from '../api/types';

/** What a version's `model` attribute says about an AI model (docker repositories). */
export interface ModelInfo {
  runtime: string;
  format?: string;
  name?: string;
  family?: string;
  architecture?: string;
  parameters?: string;
  quantization?: string;
  precision?: string;
  context_length?: number;
  weights_bytes?: number;
  weight_files?: number;
}

export const RUNTIME_LABEL: Record<string, string> = {
  ollama: 'Ollama',
  docker: 'Docker Model Runner',
  modelpack: 'CNCF ModelPack',
};

const str = (v: unknown) => (typeof v === 'string' && v.trim() ? v.trim() : undefined);
const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : undefined);

/** The model a version holds, or undefined for anything that is not a model. */
export function modelOf(c: Pick<ComponentDetail, 'format' | 'attributes'>): ModelInfo | undefined {
  const m = c.format === 'docker' ? c.attributes?.model : undefined;
  if (!m || typeof m !== 'object') return undefined;
  const r = m as Record<string, unknown>;
  const runtime = str(r.runtime);
  if (!runtime) return undefined;
  return {
    runtime,
    format: str(r.format),
    name: str(r.name),
    family: str(r.family),
    architecture: str(r.architecture),
    parameters: str(r.parameters),
    quantization: str(r.quantization),
    precision: str(r.precision),
    context_length: num(r.context_length),
    weights_bytes: num(r.weights_bytes),
    weight_files: num(r.weight_files),
  };
}
