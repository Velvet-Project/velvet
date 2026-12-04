import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import ProblemReportDialog from '../ProblemReportDialog';
import {
  logDiagnosticEvent,
  recordDiagnosticError,
  resetDiagnostics,
} from '../../../modules/diagnostics/diagnosticsLog';
import { setDiscreetMode } from '../../../modules/discreet/discreetMode';
import { resetProblemReportStatus } from '../../../modules/diagnostics/openProblemReport';
import { VelvetSdkError } from '../../../platform/velvet/velvetSdkError';
import {
  captureAccount,
  observeOfflineAccount,
  type AccountToken,
} from '../../../modules/user-data/accountState';
import { resetProblemReportAccountWatch } from '../../../modules/diagnostics/problemReportAccount';

const sdk = vi.hoisted(() => ({
  readProblemReportStatus: vi.fn(),
  sendProblemReport: vi.fn(),
  deleteOwnProblemReport: vi.fn(async () => undefined),
}));
vi.mock('../../../platform/velvet/problemReportsSdk', () => sdk);
vi.mock('../../../hooks/useVersion', () => ({
  useVersion: () => ({ versionInfo: { version: '2026.11.19' }, loading: false, error: null }),
}));
const capture = vi.hoisted(() => vi.fn());
vi.mock('../../../modules/diagnostics/screenshot', () => ({ capturePageScreenshot: capture }));

const signIn = (name: string) => {
  observeOfflineAccount(`oidc\0https://issuer.example\0${name}`, name[0].repeat(64));
  resetProblemReportAccountWatch();
};

const renderDialog = (onClose = vi.fn(), account: AccountToken = captureAccount()) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { unmount } = render(
    <QueryClientProvider client={client}>
      <ProblemReportDialog origin="settings" account={account} onClose={onClose} />
    </QueryClientProvider>
  );
  return { onClose, account, unmount };
};

beforeEach(() => {
  signIn('alice');
  sdk.readProblemReportStatus.mockResolvedValue({
    enabled: true,
    retentionDays: 14,
    parts: ['device', 'logs', 'errors', 'playback', 'screenshot'],
    limits: {},
  });
  capture.mockResolvedValue({
    status: 'captured',
    blob: new Blob(['png'], { type: 'image/png' }),
    width: 10,
    height: 10,
  });
  globalThis.URL.createObjectURL = vi.fn(() => 'blob:screenshot');
  globalThis.URL.revokeObjectURL = vi.fn();
});

afterEach(() => {
  // Unmounted first, so resetting shared state never re-renders a finished test's screen.
  cleanup();
  resetDiagnostics();
  resetProblemReportStatus();
  setDiscreetMode(false);
  vi.clearAllMocks();
});

const switchFor = (part: string) =>
  within(screen.getByTestId(`problem-report-row-${part}`)).getByRole('switch');

describe('ProblemReportDialog', () => {
  it('shows five parts, each with a switch and View, and the own-server destination', async () => {
    renderDialog();
    for (const part of ['device', 'logs', 'errors', 'playback', 'screenshot']) {
      expect(switchFor(part)).toHaveAttribute('aria-checked', 'true');
      expect(
        within(screen.getByTestId(`problem-report-row-${part}`)).getByRole('button', {
          name: /View/,
        })
      ).toBeInTheDocument();
    }
    // The person's own server, never by its domain or address.
    const destination = screen.getByTestId('problem-report-destination');
    expect(destination).toHaveTextContent(
      'Sends only to your Velvet server. Nothing goes to the Velvet project or anyone else.'
    );
    expect(destination.textContent).not.toContain(window.location.host);
    await waitFor(() => expect(capture).toHaveBeenCalledTimes(1));
  });

  it('starts with screenshot and playback state off in discreet mode, and takes no screenshot', async () => {
    setDiscreetMode(true);
    renderDialog();
    expect(switchFor('screenshot')).toHaveAttribute('aria-checked', 'false');
    expect(switchFor('playback')).toHaveAttribute('aria-checked', 'false');
    expect(switchFor('logs')).toHaveAttribute('aria-checked', 'true');
    await new Promise((resolve) => setTimeout(resolve, 0));
    expect(capture).not.toHaveBeenCalled();
  });

  it('warns under the description, the only free text, who can read it', () => {
    renderDialog();
    const box = screen.getByLabelText(/What happened\?/);
    expect(box).toHaveAccessibleDescription(
      "Don't include passwords or private details. Admins of your server can read this."
    );
    expect(box).toHaveAttribute('maxLength', '2000');
  });

  it('View shows exactly the typed content Send would send', async () => {
    const user = userEvent.setup();
    recordDiagnosticError({
      source: 'server',
      code: 'internal_error',
      status: 500,
      route: 'GET /api/v1/scenes/{sceneId}',
      requestId: '6f1c2a9e8b7d4c3f2e1d0c9b8a7f6e5d',
    });
    logDiagnosticEvent('console.error', { count: 1 });
    renderDialog();
    await user.click(
      within(screen.getByTestId('problem-report-row-logs')).getByRole('button', { name: 'View' })
    );
    const preview = screen.getByTestId('problem-report-preview-logs');
    expect(preview).toHaveTextContent('api.request_failed');
    expect(preview).toHaveTextContent('GET /api/v1/scenes/{sceneId}');
    expect(preview).toHaveTextContent('console.error');
    expect(preview.textContent).not.toContain('message');
  });

  it('sends only the parts left on and shows the reference code', async () => {
    const user = userEvent.setup();
    sdk.sendProblemReport.mockResolvedValue({
      referenceCode: 'VLV-7K2M-9QXD',
      createdAt: '2026-11-20T10:00:00Z',
      expiresAt: '2026-12-04T10:00:00Z',
      parts: ['device', 'logs', 'errors'],
      serverRedactions: 0,
    });
    renderDialog();
    await waitFor(() => expect(capture).toHaveBeenCalled());
    await user.click(switchFor('playback'));
    await user.click(switchFor('screenshot'));
    await user.type(screen.getByLabelText(/What happened/), 'It froze at jane@example.com');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    const receipt = await screen.findByTestId('problem-report-reference');
    expect(receipt).toHaveTextContent('VLV-7K2M-9QXD');
    const [token, submission] = sdk.sendProblemReport.mock.calls[0];
    // Sent for the account the sheet was opened for.
    expect(token.subject).toContain('alice');
    expect(Object.keys(submission.parts).sort()).toEqual(['device', 'errors', 'logs']);
    expect(submission.description).toBe('It froze at [email]');
  });

  it('keeps the report to send again after a refusal', async () => {
    const user = userEvent.setup();
    sdk.sendProblemReport.mockRejectedValueOnce(
      new VelvetSdkError('busy', 'problem_report_rate_limited', {
        status: 429,
        method: 'POST',
        retryAfterMs: 120_000,
      })
    );
    renderDialog();
    await user.type(screen.getByLabelText(/What happened/), 'Stalls');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('Try again in 2 minutes.');
    expect(screen.getByLabelText(/What happened/)).toHaveValue('Stalls');
    expect(screen.getByRole('button', { name: 'Send' })).toBeEnabled();
  });

  it('says so when the browser cannot make a screenshot', async () => {
    capture.mockResolvedValueOnce({ status: 'unsupported' });
    renderDialog();
    expect(
      await screen.findByText("This browser can't make a screenshot of the app.")
    ).toBeInTheDocument();
    expect(switchFor('screenshot')).toHaveAttribute('aria-checked', 'false');
  });

  it('makes no screenshot, and says so, when the screenshot code fails', async () => {
    // A chunk that fails to load rejects the same way.
    capture.mockRejectedValueOnce(new Error('chunk failed'));
    renderDialog();
    expect(
      await screen.findByText("This browser can't make a screenshot of the app.")
    ).toBeInTheDocument();
    expect(switchFor('screenshot')).toHaveAttribute('aria-checked', 'false');
  });

  it('sends nothing once the account it was opened for has gone', async () => {
    const user = userEvent.setup();
    const { account } = renderDialog();
    await user.type(screen.getByLabelText(/What happened/), 'Stalls');
    signIn('bob');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(
      "You're signed in as someone else now"
    );
    expect(sdk.sendProblemReport).not.toHaveBeenCalled();
    expect(account.subject).toContain('alice');
  });

  it('keeps one upload across a failed and a repeated Send', async () => {
    const user = userEvent.setup();
    const uploads: unknown[] = [];
    sdk.sendProblemReport
      .mockImplementationOnce(async (_token, _submission, upload) => {
        upload.current = {
          id: 'report-1',
          referenceCode: 'c',
          chunkBytes: 4,
          fingerprint: 'f',
          received: {},
        };
        uploads.push(upload);
        throw new TypeError('network');
      })
      .mockImplementationOnce(async (_token, _submission, upload) => {
        uploads.push(upload);
        return {
          referenceCode: 'VLV-7K2M-9QXD',
          createdAt: '',
          expiresAt: '',
          parts: [],
          serverRedactions: 0,
        };
      });
    renderDialog();
    await user.type(screen.getByLabelText(/What happened/), 'Stalls');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByRole('alert');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByTestId('problem-report-reference');
    expect(uploads[1]).toBe(uploads[0]);
    expect((uploads[1] as { current: unknown }).current).toBeNull();
  });

  it('deletes an upload a failed Send left behind when the sheet closes', async () => {
    const user = userEvent.setup();
    sdk.sendProblemReport.mockImplementationOnce(async (_token, _submission, upload) => {
      upload.current = {
        id: 'report-1',
        referenceCode: 'VLV-LEFT-0001',
        chunkBytes: 4,
        fingerprint: 'f',
        received: {},
      };
      throw new TypeError('network');
    });
    const { unmount } = renderDialog();
    await user.type(screen.getByLabelText(/What happened/), 'Stalls');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByRole('alert');
    unmount();
    expect(sdk.deleteOwnProblemReport).toHaveBeenCalledWith(expect.anything(), 'VLV-LEFT-0001');
  });

  it('leaves an upload alone on close once Core said the draft is another account', async () => {
    const user = userEvent.setup();
    const { retireProblemReportAccount } =
      await import('../../../modules/diagnostics/problemReportAccount');
    sdk.sendProblemReport.mockImplementationOnce(async (_token, _submission, upload) => {
      upload.current = {
        id: 'report-1',
        referenceCode: 'VLV-SPNT-0001',
        chunkBytes: 4,
        fingerprint: 'f',
        received: {},
      };
      // What the SDK does on 409 account_mismatch.
      retireProblemReportAccount();
      throw new TypeError('account changed');
    });
    const { unmount } = renderDialog();
    await user.type(screen.getByLabelText(/What happened/), 'Stalls');
    await user.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByRole('alert');
    unmount();
    expect(sdk.deleteOwnProblemReport).not.toHaveBeenCalled();
  });
});
