import { describe, expect, it } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import type { PendingPromotion } from '../api/types';
import { server } from '../mocks/node';
import { renderApp } from './render';

describe('Promotions (four eyes)', () => {
  it('lists a waiting promotion and approves it', async () => {
    const user = userEvent.setup();
    renderApp('/promotions');
    const row = (await screen.findByText(/Release 2026\.11/)).closest('tr')!;
    expect(within(row).getByText('docker-prod')).toBeInTheDocument();
    expect(within(row).getByText('Waiting')).toBeInTheDocument();
    await user.click(within(row).getByRole('button', { name: 'Approve' }));
    // A dialog asks for an optional note before the decision goes out.
    const dialog = await screen.findByRole('alertdialog');
    await user.type(within(dialog).getByLabelText(/^Note for/), 'Checked the changelog');
    await user.click(within(dialog).getByRole('button', { name: 'Approve and promote' }));
    expect(await screen.findByText(/^Promoted .* to docker-prod\.$/)).toBeInTheDocument();
    expect(await screen.findByText('Nothing waits for approval.')).toBeInTheDocument();
  });

  it('withdraws one\'s own request: no note "for" oneself, and the toast says withdrawn', async () => {
    const own: PendingPromotion = {
      id: '7d1c2a40-0000-4000-8000-000000000001', component_id: 'c_8815', namespace: '', name: 'payments-api', version: '2.16.0', format: 'docker',
      from: 'docker-staging', to: 'docker-prod', move: false, status: 'pending', note: '', requested_by: 'd.ismoilov', requested_at: new Date().toISOString(),
    };
    let decided: string | null = null;
    server.use(
      http.get('*/api/v1/promotion-requests', () => HttpResponse.json({ items: decided ? [] : [own] })),
      http.post('*/api/v1/promotion-requests/:id/:decision', ({ params }) => {
        decided = String(params.decision);
        return HttpResponse.json({ ...own, status: 'rejected', decided_by: 'd.ismoilov' });
      }),
    );
    const user = userEvent.setup();
    renderApp('/promotions');
    const row = (await screen.findByText('payments-api@2.16.0')).closest('tr')!;
    await user.click(within(row).getByRole('button', { name: 'Withdraw' }));
    const dialog = await screen.findByRole('alertdialog', { name: 'Withdraw your request?' });
    expect(within(dialog).queryByLabelText(/^Note for/)).not.toBeInTheDocument();
    await user.type(within(dialog).getByLabelText(/^Why you withdraw it/), 'Wrong build');
    await user.click(within(dialog).getByRole('button', { name: 'Withdraw' }));
    expect(await screen.findByText('Withdrew your request to promote payments-api@2.16.0 to docker-prod.')).toBeInTheDocument();
    expect(screen.queryByText(/^Rejected the promotion/)).not.toBeInTheDocument();
    expect(decided).toBe('reject');
  });

  it('tells about waiting promotions in the bell', async () => {
    const user = userEvent.setup();
    renderApp('/repositories');
    await user.click(await screen.findByRole('button', { name: /^Notifications/ }));
    const panel = screen.getByRole('region', { name: 'Notifications' });
    expect(await within(panel).findByText('A promotion waits for your approval')).toBeInTheDocument();
  });
});
