import { screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';
import { renderApp } from './render';

describe('what the upload scan found in a package', () => {
  it('says in words that an MLflow model file is unsafe to load, and what it imports', async () => {
    const user = userEvent.setup();
    renderApp('/browse?repo=mlflow-artifacts&ns=4&name=m-7c1e9a20b4d84f0e');
    const head = await screen.findByRole('region', { name: /m-7c1e9a20b4d84f0e/ });
    expect(await within(head).findByText(/Unsafe to load: model\.pkl runs code when loaded/)).toBeInTheDocument();

    const panel = await screen.findByRole('region', { name: 'Model scan' });
    expect(within(panel).getByText('1 file is unsafe to load: loading runs code someone could have put there.')).toBeInTheDocument();
    const item = within(panel).getByText('model.pkl').closest('li')!;
    expect(within(item).getByText('Unsafe to load')).toBeInTheDocument();
    expect(within(item).getByText(/Loading it runs sklearn\.ensemble\._forest\.RandomForestClassifier/)).toBeInTheDocument();
    await user.click(within(item).getByText('6 imports'));
    expect(within(item).getByText('numpy.ndarray')).toBeInTheDocument();
    expect(within(item).getAllByText(/runs code/).length).toBeGreaterThan(0);

    // The Files tab marks the file too.
    await user.click(within(head).getByRole('tab', { name: 'Files' }));
    const row = (await screen.findByRole('link', { name: /artifacts\/model\.pkl/ })).closest('tr')!;
    expect(within(row).getByText('Unsafe to load')).toBeInTheDocument();
    const mlmodel = screen.getByRole('link', { name: /artifacts\/MLmodel/ }).closest('tr')!;
    expect(within(mlmodel).queryByText('Unsafe to load')).not.toBeInTheDocument();
  });

  it('lists the libraries shaded into a Maven fat JAR', async () => {
    const user = userEvent.setup();
    renderApp('/browse?repo=maven-releases&ns=com.acme.data&name=spark-etl_2.13&version=1.6.0');
    const panel = await screen.findByRole('region', { name: 'Embedded libraries (10)' });
    expect(within(panel).getByText('com.fasterxml.jackson.core:jackson-databind')).toBeInTheDocument();
    expect(within(panel).getByText('2.18.2')).toBeInTheDocument();
    expect(within(panel).queryByText('org.yaml:snakeyaml')).not.toBeInTheDocument();
    await user.click(within(panel).getByRole('button', { name: 'Show all 10' }));
    expect(within(panel).getByText('org.yaml:snakeyaml')).toBeInTheDocument();
    expect(within(panel).getByRole('button', { name: 'Show fewer' })).toHaveAttribute('aria-expanded', 'true');
  });

  it('shows neither panel for packages without scan results or embedded libraries', async () => {
    renderApp('/browse?repo=npm-internal&ns=@acme&name=ui-kit');
    await screen.findByRole('region', { name: 'Version' });
    expect(screen.queryByRole('region', { name: 'Model scan' })).not.toBeInTheDocument();
    expect(screen.queryByRole('region', { name: /^Embedded libraries/ })).not.toBeInTheDocument();
  });
});
