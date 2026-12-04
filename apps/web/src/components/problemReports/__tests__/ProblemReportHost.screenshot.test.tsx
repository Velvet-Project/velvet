import { act, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { expect, it, vi } from 'vitest';

import ProblemReportHost from '../ProblemReportHost';
import { openProblemReport } from '../../../modules/diagnostics/openProblemReport';
import { observeOfflineAccount } from '../../../modules/user-data/accountState';
import { resetProblemReportAccountWatch } from '../../../modules/diagnostics/problemReportAccount';

// The screenshot code is a chunk of its own, fetched beside the sheet's so the capture on open
// does not wait for it. Its own file: the sheet loads once per module graph.

const screenshotModule = vi.hoisted(() => ({ loads: 0 }));
vi.mock('../../../modules/diagnostics/screenshot', () => {
  screenshotModule.loads += 1;
  return { capturePageScreenshot: vi.fn() };
});
vi.mock('../ProblemReportDialog', () => ({
  default: () => <div role="dialog" data-testid="sheet" />,
}));

it('fetches the screenshot code with the sheet, not before it opens', async () => {
  observeOfflineAccount(`oidc\0https://issuer.example\0alice`, 'a'.repeat(64));
  resetProblemReportAccountWatch();
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ProblemReportHost />
    </QueryClientProvider>
  );
  expect(screenshotModule.loads).toBe(0);

  act(() => openProblemReport('settings'));
  await screen.findByTestId('sheet');
  await vi.waitFor(() => expect(screenshotModule.loads).toBe(1));
});
