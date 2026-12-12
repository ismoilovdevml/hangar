import { describe, expect, it } from 'vitest';
import { gpuMemory } from './ModelCard';

describe('gpuMemory', () => {
  it('estimates the memory of the weights and the smallest GPU that holds them', () => {
    expect(gpuMemory(4.7 * 1024 ** 3)).toBe('About 5.6 GiB with a short context; fits one 8 GB GPU (RTX 4060)');
    expect(gpuMemory(15 * 1024 ** 3)).toBe('About 18 GiB with a short context; fits one 24 GB GPU (L4, RTX 4090)');
    expect(gpuMemory(30 * 1024 ** 2)).toBe('About 36 MiB with a short context; fits one 8 GB GPU (RTX 4060)');
    expect(gpuMemory(140 * 1024 ** 3)).toMatch(/needs several GPUs$/);
  });
});
