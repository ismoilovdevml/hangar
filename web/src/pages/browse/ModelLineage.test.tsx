import { render, screen, within } from '@testing-library/react';
import type { ReactNode } from 'react';
import { describe, expect, it, vi } from 'vitest';
import type { ModelLineage } from '../../api/types';
import { ModelLineagePanel } from './ModelLineage';

let data: ModelLineage | null = null;
vi.mock('../../api/catalog', () => ({ useComponentLineage: () => ({ data }) }));
vi.mock('@tanstack/react-router', () => ({
  Link: ({ children, search }: { children: ReactNode; search: { repo: string; name: string } }) => <a href={`/browse?repo=${search.repo}&name=${search.name}`}>{children}</a>,
}));

const model = (name: string, extra: Partial<ModelLineage['derivatives'][number]> = {}) => ({
  component_id: `c_${name}`,
  repository: 'hf-proxy',
  namespace: 'acme',
  name,
  version: 'abc',
  created_at: '2026-12-01T00:00:00Z',
  ...extra,
});

describe('ModelLineagePanel', () => {
  it('shows nothing without bases or derivatives', () => {
    data = { bases: [], derivatives: [] };
    const { container } = render(<ModelLineagePanel componentId="c1" />);
    expect(container).toBeEmptyDOMElement();
  });

  it('lists the base models and the derived ones', () => {
    data = {
      bases: [
        { name: 'meta-llama/Llama-3.1-8B', relation: 'finetune', models: [model('Llama-3.1-8B', { namespace: 'meta-llama' })] },
        { name: 'other/base', models: [] },
      ],
      derivatives: Array.from({ length: 10 }, (_, i) => model(`ft-${i}`, i === 0 ? { relation: 'quantized' } : {})),
      more: true,
    };
    render(<ModelLineagePanel componentId="c1" />);
    const bases = screen.getByRole('list', { name: 'Base models' });
    expect(within(bases).getByText('Fine-tuned from')).toBeInTheDocument();
    expect(within(bases).getByRole('link', { name: 'meta-llama/Llama-3.1-8B' })).toHaveAttribute('href', '/browse?repo=hf-proxy&name=Llama-3.1-8B');
    expect(within(bases).getByText('other/base')).toBeInTheDocument();
    expect(within(bases).getByText(/not in Hangar/)).toBeInTheDocument();
    const derived = screen.getByRole('list', { name: 'Derived models' });
    expect(within(derived).getAllByRole('link')).toHaveLength(8);
    expect(within(derived).getByText('and 2 more')).toBeInTheDocument();
    expect(within(derived).getByText(/quantization/)).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: /Derived models 10\+/ })).toBeInTheDocument();
  });
});
