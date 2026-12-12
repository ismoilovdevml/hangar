import { describe, expect, it } from 'vitest';
import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { renderApp } from './render';

describe('Move repositories here', () => {
  it('picks repositories of other stores and starts the move task', async () => {
    renderApp('/blob-stores/s3-eu-primary');
    const user = userEvent.setup();
    await user.click(await screen.findByRole('button', { name: 'Move repositories here' }));
    const dialog = await screen.findByRole('dialog', { name: /Move repositories to s3-eu-primary/ });
    const boxes = await within(dialog).findAllByRole('checkbox');
    expect(boxes.length).toBeGreaterThan(0);
    await user.click(boxes[0]!);
    await user.click(within(dialog).getByRole('button', { name: 'Start the move' }));
    expect(await screen.findByText(/The move started/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Follow the run' })).toHaveAttribute('href', expect.stringContaining('/tasks/t_move_to_s3_eu_primary'));
  });
});
