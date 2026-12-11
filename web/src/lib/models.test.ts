import { describe, expect, it } from 'vitest';
import { modelOf } from './models';

describe('modelOf', () => {
  it('reads the model attribute of docker versions only', () => {
    const attributes = { model: { runtime: 'ollama', format: 'gguf', parameters: '23M', weights_bytes: 45949216, weight_files: 1, context_length: 'x' } };
    expect(modelOf({ format: 'docker', attributes })).toMatchObject({ runtime: 'ollama', format: 'gguf', parameters: '23M', weights_bytes: 45949216, weight_files: 1 });
    expect(modelOf({ format: 'docker', attributes })?.context_length).toBeUndefined();
    expect(modelOf({ format: 'npm', attributes })).toBeUndefined();
    expect(modelOf({ format: 'docker', attributes: { model: { format: 'gguf' } } })).toBeUndefined();
    expect(modelOf({ format: 'docker', attributes: {} })).toBeUndefined();
  });

  it('describes Hugging Face models, not datasets', () => {
    const attributes = { kind: 'model', pipeline_tag: 'text-generation', library_name: 'transformers', gated: 'manual' };
    expect(modelOf({ format: 'huggingface', attributes })).toEqual({ runtime: 'huggingface', task: 'text-generation', library: 'transformers', gated: 'manual' });
    expect(modelOf({ format: 'huggingface', attributes: { kind: 'dataset' } })).toBeUndefined();
  });
});
