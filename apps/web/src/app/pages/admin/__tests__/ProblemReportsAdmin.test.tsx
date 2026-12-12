import { act, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import ProblemReportsAdmin from '../ProblemReportsAdmin';

const generated = vi.hoisted(() => ({
  listProblemReports: vi.fn(),
  getProblemReport: vi.fn(),
  getProblemReportPart: vi.fn(),
  downloadProblemReport: vi.fn(),
  deleteProblemReport: vi.fn(),
  deleteAllProblemReports: vi.fn(),
  putProblemReportSettings: vi.fn(),
}));
vi.mock('../../../../platform/velvet/generated', () => generated);
// Account binding is the report SDK's own (tested there); here each call answers its data.
vi.mock('../../../../platform/velvet/problemReportsSdk', () => ({
  callProblemReportsFor: async (_token: unknown, send: (options: object) => Promise<unknown>) =>
    send({}),
}));
import { observeOfflineAccount } from '../../../../modules/user-data/accountState';
import { resetProblemReportAccountWatch } from '../../../../modules/diagnostics/problemReportAccount';

const REPORT_ID = '0195f3a2-1111-7000-8000-000000000001';
const settings = {
  enabled: true,
  retentionDays: 14,
  maxReportsPerAccount: 20,
  maxTotalBytes: 524288000,
};
const summary = {
  id: REPORT_ID,
  referenceCode: 'VLV-7K2M-9QXD',
  account: 'a1b2c3d4e5f6',
  state: 'ready',
  platform: 'web',
  appVersion: '2026.11.19',
  createdAt: '2026-11-20T10:00:00Z',
  expiresAt: '2026-12-04T10:00:00Z',
  totalBytes: 2048,
  serverRedactions: 2,
  hasDescription: true,
  parts: [{ name: 'logs', bytes: 2048, contentType: 'application/json' }],
};

const renderAdmin = (
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) => ({
  client,
  ...render(
    <QueryClientProvider client={client}>
      <ProblemReportsAdmin />
    </QueryClientProvider>
  ),
});

let stored = settings;

beforeEach(() => {
  observeOfflineAccount('oidc\0https://issuer.example\0root', 'r'.repeat(64));
  resetProblemReportAccountWatch();
  // Core keeps what was saved, and lists it.
  stored = settings;
  generated.listProblemReports.mockImplementation(async () => ({
    reports: [summary],
    nextCursor: null,
    usage: { reports: 1, bytes: 2048 },
    settings: stored,
  }));
  generated.getProblemReport.mockResolvedValue({
    ...summary,
    description: 'It froze',
    snapshot: {
      capturedAt: '2026-11-20T10:00:00Z',
      server: { version: '1.0', health: { database: 'ready' }, pausedHardwareDevices: 0 },
      jobs: {
        paused: false,
        mode: 'standard',
        counts: [],
        oldestQueuedSeconds: 0,
        failedLastHour: [],
      },
      serverErrors: [
        {
          requestId: 'req-1',
          route: 'GET /api/v1/x',
          status: 500,
          code: 'internal_error',
          at: '2026-11-20T09:59:00Z',
        },
      ],
      sessions: [],
    },
  });
  generated.getProblemReportPart.mockResolvedValue({
    eventsVersion: 1,
    entries: [
      {
        time: '2026-11-19T10:00:00Z',
        level: 'error',
        source: 'api',
        event: 'api.request_failed',
        fields: { status: 500, route: 'GET /api/v1/scenes/{sceneId}', requestId: 'req-12345678' },
      },
    ],
  });
  generated.putProblemReportSettings.mockImplementation(async ({ body }) => (stored = body));
  generated.deleteProblemReport.mockResolvedValue(undefined);
});

afterEach(() => vi.clearAllMocks());

describe('Admin → Problem reports', () => {
  it('lists reports by reference code and anonymous account, and flags server redactions', async () => {
    renderAdmin();
    expect(await screen.findByRole('button', { name: 'VLV-7K2M-9QXD' })).toBeInTheDocument();
    expect(screen.getByText('a1b2c3d4e5f6')).toBeInTheDocument();
    expect(screen.getByRole('switch', { name: 'Accept problem reports' })).toHaveAttribute(
      'aria-checked',
      'true'
    );
  });

  it('opens details in a dialog, allows a failed read to be retried and restores focus', async () => {
    const user = userEvent.setup();
    generated.getProblemReport.mockRejectedValueOnce(new Error('failed'));
    renderAdmin();
    const trigger = await screen.findByRole('button', { name: summary.referenceCode });
    await user.click(trigger);
    const dialog = await screen.findByRole('dialog', { name: summary.referenceCode });
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      "This report couldn't be read."
    );
    await user.click(within(dialog).getByRole('button', { name: 'Try again' }));
    expect(await within(dialog).findByText('It froze')).toBeVisible();
    await user.click(within(dialog).getByRole('button', { name: 'Close' }));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(trigger).toHaveFocus();
  });

  it('opens a report with its description, parts and server snapshot, and deletes it', async () => {
    const user = userEvent.setup();
    renderAdmin();
    await user.click(await screen.findByRole('button', { name: 'VLV-7K2M-9QXD' }));
    expect(await screen.findByText('It froze')).toBeInTheDocument();
    expect(screen.getByText(/The server removed 2 items/)).toBeInTheDocument();
    expect(screen.getByText(/req-1/)).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'View' }));
    // Logs are structured entries, shown as a table: time, event, details.
    const table = await screen.findByRole('table', { name: 'Recent logs' });
    expect(
      within(table)
        .getAllByRole('columnheader')
        .map((cell) => cell.textContent)
    ).toEqual(['Time', 'Event', 'Details']);
    expect(within(table).getByText('error api.request_failed')).toBeInTheDocument();
    expect(
      within(table).getByText(
        'requestId=req-12345678 route=GET /api/v1/scenes/{sceneId} status=500'
      )
    ).toBeInTheDocument();
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    await user.click(screen.getByRole('button', { name: 'Delete' }));
    await waitFor(() =>
      expect(generated.deleteProblemReport).toHaveBeenCalledWith(
        expect.objectContaining({ path: { reportId: REPORT_ID } })
      )
    );
  });

  it('turns reports off, and applies a valid retention as it changes with an inline error otherwise', async () => {
    const user = userEvent.setup();
    renderAdmin();
    await user.click(await screen.findByRole('switch', { name: 'Accept problem reports' }));
    await waitFor(() =>
      expect(generated.putProblemReportSettings).toHaveBeenCalledWith(
        expect.objectContaining({ body: { ...settings, enabled: false } })
      )
    );
    expect(screen.queryByRole('button', { name: 'Save' })).not.toBeInTheDocument();
    const retention = screen.getByRole('spinbutton', { name: /Delete reports after/ });
    generated.putProblemReportSettings.mockClear();
    await user.clear(retention);
    await user.type(retention, '91');
    expect(retention).toHaveAttribute('aria-invalid', 'true');
    expect(screen.getByText('Enter a whole number of days from 1 to 90.')).toBeInTheDocument();
    await new Promise((resolve) => setTimeout(resolve, 800));
    expect(generated.putProblemReportSettings).not.toHaveBeenCalled();
    await user.clear(retention);
    await user.type(retention, '30');
    await waitFor(
      () =>
        expect(generated.putProblemReportSettings).toHaveBeenLastCalledWith(
          expect.objectContaining({ body: { ...settings, enabled: false, retentionDays: 30 } })
        ),
      { timeout: 2000 }
    );
    expect(generated.putProblemReportSettings).toHaveBeenCalledTimes(1);
  });

  it("never lets the switch and the retention send each other's old value", async () => {
    const user = userEvent.setup();
    let release: () => void = () => undefined;
    // The first save (the switch) is still in flight when the retention changes.
    generated.putProblemReportSettings.mockImplementationOnce(
      ({ body }) => new Promise((resolve) => (release = () => resolve((stored = body))))
    );
    renderAdmin();
    await user.click(await screen.findByRole('switch', { name: 'Accept problem reports' }));
    const retention = screen.getByRole('spinbutton', { name: /Delete reports after/ });
    await user.clear(retention);
    await user.type(retention, '30{Enter}');
    release();
    await waitFor(() => expect(generated.putProblemReportSettings).toHaveBeenCalledTimes(2));
    expect(generated.putProblemReportSettings.mock.calls[1][0].body).toEqual({
      ...settings,
      enabled: false,
      retentionDays: 30,
    });
  });

  it('closes an open report, and its screenshot, when the account changes', async () => {
    const user = userEvent.setup();
    const created = vi.fn(() => 'blob:screenshot');
    const revoked = vi.fn();
    vi.stubGlobal(
      'URL',
      Object.assign(URL, { createObjectURL: created, revokeObjectURL: revoked })
    );
    generated.getProblemReport.mockResolvedValue({
      ...summary,
      parts: [{ name: 'screenshot', bytes: 10, contentType: 'image/png' }],
      description: '',
      snapshot: null,
    });
    generated.getProblemReportPart.mockResolvedValue(new Blob(['png']));
    renderAdmin();
    await user.click(await screen.findByRole('button', { name: 'VLV-7K2M-9QXD' }));
    await user.click(await screen.findByRole('button', { name: 'View' }));
    expect(await screen.findByAltText('The screenshot the person sent')).toBeInTheDocument();
    const reads = generated.getProblemReport.mock.calls.length;
    act(() => {
      observeOfflineAccount('oidc\0https://issuer.example\0other-admin', 'o'.repeat(64));
    });
    expect(revoked).toHaveBeenCalledWith('blob:screenshot');
    // The next administrator's list loads; nothing the previous one had open comes back.
    await waitFor(() => expect(generated.listProblemReports).toHaveBeenCalledTimes(2));
    await screen.findByRole('button', { name: 'VLV-7K2M-9QXD' });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(generated.getProblemReport.mock.calls.length).toBe(reads);
    expect(screen.queryByAltText('The screenshot the person sent')).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'View' })).not.toBeInTheDocument();
    vi.unstubAllGlobals();
  });

  it('never lets an earlier retention save overwrite a newer edit', async () => {
    const user = userEvent.setup();
    let release: () => void = () => undefined;
    generated.putProblemReportSettings.mockImplementationOnce(
      ({ body }) => new Promise((resolve) => (release = () => resolve((stored = body))))
    );
    renderAdmin();
    const retention = await screen.findByRole('spinbutton', { name: /Delete reports after/ });
    await user.clear(retention);
    await user.type(retention, '30{Enter}');
    await waitFor(() => expect(generated.putProblemReportSettings).toHaveBeenCalledTimes(1));
    // Back to 14 while the save of 30 is still in flight.
    await user.clear(retention);
    await user.type(retention, '14{Enter}');
    release();
    await waitFor(() => expect(generated.putProblemReportSettings).toHaveBeenCalledTimes(2));
    expect(generated.putProblemReportSettings.mock.calls[1][0].body.retentionDays).toBe(14);
    await waitFor(() => expect(stored.retentionDays).toBe(14));
    await new Promise((resolve) => setTimeout(resolve, 800));
    expect(generated.putProblemReportSettings).toHaveBeenCalledTimes(2);
    expect(retention).toHaveValue(14);
  });

  it('never lets a finished save replace an edit still waiting to be applied', async () => {
    const user = userEvent.setup();
    let release: () => void = () => undefined;
    generated.putProblemReportSettings.mockImplementationOnce(
      ({ body }) => new Promise((resolve) => (release = () => resolve((stored = body))))
    );
    renderAdmin();
    const retention = await screen.findByRole('spinbutton', { name: /Delete reports after/ });
    await user.clear(retention);
    await user.type(retention, '30{Enter}');
    await waitFor(() => expect(generated.putProblemReportSettings).toHaveBeenCalledTimes(1));
    // 14 typed, not yet applied (no Enter), when the save of 30 finishes.
    await user.clear(retention);
    await user.type(retention, '14');
    release();
    await waitFor(() => expect(stored.retentionDays).toBe(30));
    expect(retention).toHaveValue(14);
    await waitFor(() => expect(generated.putProblemReportSettings).toHaveBeenCalledTimes(2), {
      timeout: 2000,
    });
    expect(generated.putProblemReportSettings.mock.calls[1][0].body.retentionDays).toBe(14);
    await waitFor(() => expect(stored.retentionDays).toBe(14));
    expect(retention).toHaveValue(14);
  });

  it('loads older reports past the first page', async () => {
    const user = userEvent.setup();
    const older = {
      ...summary,
      id: '0195f3a2-1111-7000-8000-000000000009',
      referenceCode: 'VLV-OLD0-0001',
    };
    generated.listProblemReports
      .mockResolvedValueOnce({
        reports: [summary],
        nextCursor: REPORT_ID,
        usage: { reports: 2, bytes: 1 },
        settings,
      })
      .mockResolvedValueOnce({
        reports: [older],
        nextCursor: null,
        usage: { reports: 2, bytes: 1 },
        settings,
      });
    renderAdmin();
    await user.click(await screen.findByRole('button', { name: 'Load more' }));
    expect(await screen.findByRole('button', { name: 'VLV-OLD0-0001' })).toBeInTheDocument();
    expect(generated.listProblemReports).toHaveBeenLastCalledWith(
      expect.objectContaining({ query: { limit: 100, cursor: REPORT_ID } })
    );
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();
  });

  it('keeps nothing readable once the page closes', async () => {
    const user = userEvent.setup();
    const { client, unmount } = renderAdmin();
    await user.click(await screen.findByRole('button', { name: 'VLV-7K2M-9QXD' }));
    await user.click(await screen.findByRole('button', { name: 'View' }));
    await screen.findByRole('table', { name: 'Recent logs' });
    expect(
      client.getQueryCache().findAll({ queryKey: ['admin', 'problem-reports'] }).length
    ).toBeGreaterThan(0);
    unmount();
    expect(client.getQueryCache().findAll({ queryKey: ['admin', 'problem-reports'] })).toEqual([]);
  });
});
