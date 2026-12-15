import { describe, expect, it } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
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

  it('tells about waiting promotions in the bell', async () => {
    const user = userEvent.setup();
    renderApp('/repositories');
    await user.click(await screen.findByRole('button', { name: /^Notifications/ }));
    const panel = screen.getByRole('region', { name: 'Notifications' });
    expect(await within(panel).findByText('A promotion waits for your approval')).toBeInTheDocument();
  });
});
