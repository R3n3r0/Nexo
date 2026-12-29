import { configure, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import { suggestedRule } from '@/lib/insights';
import { createMockServices, sampleInsights } from '@/services/mock';
import { renderRoutes } from '@/test/render';

import { monitoringRoutes } from '../monitoringRoutes';
import { storageRoutes } from '../storageRoutes';

// The pages are lazy chunks: under the load of the whole suite they take
// longer to appear than the default waits.
configure({ asyncUtilTimeout: 5_000 });

const routes = [...monitoringRoutes(), ...storageRoutes()];

function open(path: string, options: Parameters<typeof createMockServices>[0] = {}) {
  const services = createMockServices({ initialAccessKey: 'nexoadmin', ...options });
  const result = renderRoutes(routes, { initialEntries: [path], services });
  return { ...result, user: userEvent.setup() };
}

describe('insights (D-MON-04)', { timeout: 30_000 }, () => {
  // covers: D-MON-04
  it('shows the suggestions with their numbers, the forecasts and the activity', async () => {
    open('/monitoring/insights');
    const cold = await screen.findByRole('article', { name: 'media/archive/' });
    expect(cold).toHaveTextContent('Cold data');
    expect(cold).toHaveTextContent(
      '48 GiB in 12,400 objects that nobody read for at least 30 days.',
    );
    expect(cold).toHaveTextContent('Last read 44 days ago.');
    expect(cold).toHaveTextContent(
      'Proposed rule: move the objects older than 30 days to the tier COLD.',
    );
    const hot = screen.getByRole('article', { name: 'backups/daily/' });
    expect(hot).toHaveTextContent(
      'The rule daily-to-cold moves this data to COLD, yet its transitioned versions were read 240 times (18 GiB) in the last 7 days.',
    );

    const forecasts = screen.getByRole('table', { name: 'Forecasts' });
    const rows = within(forecasts).getAllByRole('row');
    expect(rows[1]).toHaveTextContent('Drives (raw capacity)');
    expect(rows[1]).toHaveTextContent('in 86 days');
    expect(rows[1]).toHaveTextContent('High');
    expect(rows[2]).toHaveTextContent('media');
    expect(rows[2]).toHaveTextContent('Medium');

    const activity = screen.getByRole('table', { name: 'Activity of the last 30 days' });
    expect(within(activity).getAllByRole('row')[1]).toHaveTextContent('media/albums/');
    expect(within(activity).getAllByRole('row')[3]).toHaveTextContent('44 days ago');
  });

  // covers: D-MON-04
  it('opens the suggested rule in the lifecycle editor of the bucket, unsaved', async () => {
    const { user, router, services } = open('/monitoring/insights');
    const cold = await screen.findByRole('article', { name: 'media/archive/' });
    await user.click(within(cold).getByRole('button', { name: 'Create the rule' }));
    await waitFor(() => {
      expect(router.state.location.pathname).toBe('/buckets/media/lifecycle');
    });
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByDisplayValue('insights-archive-to-cold')).toBeInTheDocument();
    expect(within(dialog).getByDisplayValue('archive/')).toBeInTheDocument();
    // Nothing is saved until the user does it.
    expect((await services.lifecycle.get('media')).rules).toEqual([]);
  });

  it('asks for a remote tier before a transition', async () => {
    const report = sampleInsights(new Date());
    open('/monitoring/insights', { insights: { ...report, tiers: [] } });
    const cold = await screen.findByRole('article', { name: 'media/archive/' });
    expect(cold).toHaveTextContent('Moving it needs a remote tier.');
    expect(within(cold).queryByRole('button', { name: 'Create the rule' })).toBeNull();
    expect(
      within(cold).getByRole('link', { name: 'Add a tier on the Cluster page' }),
    ).toHaveAttribute('href', '/cluster');
  });

  it('tells while it is still learning and when it is disabled', async () => {
    const report = sampleInsights(new Date());
    const { unmount } = open('/monitoring/insights', {
      insights: {
        ...report,
        since: new Date(Date.now() - 10 * 86_400_000).toISOString(),
        suggestions: [],
      },
    });
    expect(
      await screen.findByText(/the cold data suggestions start in 20 days/),
    ).toBeInTheDocument();
    expect(screen.getByText(/No suggestion/)).toBeInTheDocument();
    unmount();

    open('/monitoring/insights', { insights: null });
    expect(await screen.findByRole('alert')).toHaveTextContent(
      'The insights are disabled on this deployment (NEXO_INSIGHTS=false).',
    );
  });

  it('builds the rule of a suggestion', () => {
    const [cold] = sampleInsights(new Date()).suggestions;
    expect(cold).toBeDefined();
    if (cold === undefined) return;
    expect(suggestedRule(cold, 'COLD')).toEqual({
      id: 'insights-archive-to-cold',
      enabled: true,
      filter: { prefix: 'archive/' },
      transitions: [{ days: 30, storageClass: 'COLD' }],
    });
    expect(suggestedRule({ ...cold, prefix: 'a b/' }, 'X').id).toBe('insights-a-b-to-x');
  });
});
