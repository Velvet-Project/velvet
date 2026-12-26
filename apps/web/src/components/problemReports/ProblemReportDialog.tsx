import React, { useEffect, useMemo, useRef, useState } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { plural, t } from '@lingui/core/macro';

import ModalDialogShell from '../ModalDialogShell';
import { problemReportRetirements } from '../../modules/diagnostics/problemReportAccount';
import { useVersion } from '../../hooks/useVersion';
import { queryKeys } from '../../platform/query/keys';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';
import {
  deleteOwnProblemReport,
  sendProblemReport,
  type OwnProblemReport,
  type ProblemReportUpload,
} from '../../platform/velvet/problemReportsSdk';
import {
  AccountChangedError,
  accountCurrent,
  type AccountToken,
} from '../../modules/user-data/accountState';
import { readDiscreetMode } from '../../modules/discreet/discreetMode';
import {
  loadScreenshot,
  useProblemReportStatus,
  type ProblemReportOrigin,
} from '../../modules/diagnostics/openProblemReport';
import {
  REPORT_PARTS,
  buildTextParts,
  defaultPartSelection,
  redactDescription,
  type ReportPartName,
  type TextPartName,
} from '../../modules/diagnostics/reportParts';
import type { ScreenshotResult } from '../../modules/diagnostics/screenshot';
import { copyText } from '../../utils/copyText';

const MAX_DESCRIPTION = 2000;

type ScreenshotState =
  | { status: 'idle' | 'capturing' | 'unsupported' }
  | { status: 'captured'; blob: Blob; url: string; width: number; height: number };

type SendState =
  | { status: 'idle' }
  | { status: 'sending'; sent: number; total: number }
  | { status: 'sent'; receipt: OwnProblemReport }
  | { status: 'failed'; message: string };

const partLabel = (part: ReportPartName): string => {
  switch (part) {
    case 'device':
      return t`Device and app`;
    case 'logs':
      return t`Recent logs`;
    case 'errors':
      return t`Recent errors`;
    case 'playback':
      return t`What was playing`;
    case 'screenshot':
      return t`Screenshot`;
  }
};

const partHelp = (part: ReportPartName): string => {
  switch (part) {
    case 'device':
      return t`Browser, system, app version and what this browser can play.`;
    case 'logs':
      return t`The last 15 minutes of what this app did, as event codes and counts. Never a message.`;
    case 'errors':
      return t`The last 50 errors, with the server's request IDs.`;
    case 'playback':
      return t`Playback session and scene IDs (never titles), the player's state and its last error.`;
    case 'screenshot':
      return t`This app's own view as it is now. Video shows as black.`;
  }
};

function failureMessage(error: unknown): string {
  if (error instanceof AccountChangedError) {
    return t`You're signed in as someone else now, so this report wasn't sent.`;
  }
  if (error instanceof VelvetSdkError) {
    if (error.status === 429) {
      const minutes = Math.max(1, Math.ceil((error.retryAfterMs ?? 60_000) / 60_000));
      return plural(minutes, {
        one: 'Too many reports were sent recently. Try again in # minute.',
        other: 'Too many reports were sent recently. Try again in # minutes.',
      });
    }
    if (error.code === 'problem_reports_disabled' || error.code === 'problem_reports_forbidden') {
      return t`This server isn't accepting problem reports.`;
    }
  }
  return t`The report couldn't be sent. Nothing was lost: you can send it again.`;
}

interface ProblemReportDialogProps {
  origin: ProblemReportOrigin;
  /** The account signed in when the sheet opened; the report is sent for it alone. */
  account: AccountToken;
  onClose: () => void;
}

/**
 * The review sheet: one row per part, each with a switch and View showing exactly what
 * Send sends, and the destination, the person's own server. Nothing is sent until Send.
 */
const ProblemReportDialog: React.FC<ProblemReportDialogProps> = ({ origin, account, onClose }) => {
  const queryClient = useQueryClient();
  const { versionInfo } = useVersion();
  const status = useProblemReportStatus();
  const discreet = useMemo(() => readDiscreetMode(), []);
  const [description, setDescription] = useState('');
  const [selected, setSelected] = useState(() => defaultPartSelection(discreet));
  const [viewing, setViewing] = useState<ReportPartName | null>(null);
  const [screenshot, setScreenshot] = useState<ScreenshotState>({ status: 'idle' });
  const [send, setSend] = useState<SendState>({ status: 'idle' });
  const [copied, setCopied] = useState(false);
  // The moment the sheet opened: every part shows (and sends) what was true then.
  const textParts = useMemo(
    () => buildTextParts(versionInfo?.version ?? ''),
    [versionInfo?.version]
  );
  const screenshotUrl = useRef<string | null>(null);
  const mounted = useRef(true);
  // The upload this sheet started, in memory only: Send after a failure resumes it.
  const upload = useRef<ProblemReportUpload | null>(null);
  // An account change while the sheet is open spends everything it made, the upload included.
  const retirementsAtOpen = useRef(problemReportRetirements());
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);

  useEffect(() => {
    if (!selected.screenshot || screenshot.status !== 'idle') return;
    setScreenshot({ status: 'capturing' });
    void loadScreenshot()
      .then(({ capturePageScreenshot }) => capturePageScreenshot())
      // Code that cannot load makes no screenshot, as a browser that cannot render one.
      .catch((): ScreenshotResult => ({ status: 'unsupported' }))
      .then((result) => {
        // A sheet closed meanwhile (an account change) keeps no screenshot.
        if (!mounted.current) return;
        if (result.status !== 'captured') {
          setScreenshot({ status: 'unsupported' });
          setSelected((current) => ({ ...current, screenshot: false }));
          return;
        }
        const url = URL.createObjectURL(result.blob);
        screenshotUrl.current = url;
        setScreenshot({
          status: 'captured',
          blob: result.blob,
          url,
          width: result.width,
          height: result.height,
        });
      });
  }, [selected.screenshot, screenshot.status]);

  useEffect(
    () => () => {
      // Closing the sheet destroys its screenshot, frozen parts and draft (component state), and
      // an upload a failed Send left on the server goes too, while its account is still the one
      // signed in (otherwise Core refuses it, and the 30-minute deadline removes it).
      if (screenshotUrl.current) URL.revokeObjectURL(screenshotUrl.current);
      screenshotUrl.current = null;
      const left = upload.current;
      upload.current = null;
      if (
        left &&
        accountCurrent(account) &&
        problemReportRetirements() === retirementsAtOpen.current
      ) {
        void deleteOwnProblemReport(account, left.referenceCode).catch(() => undefined);
      }
    },
    // The sheet is keyed by its account, so account never changes for one mount.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    []
  );

  const sending = send.status === 'sending';
  const sendPercent = sending ? Math.round((send.sent / send.total) * 100) : 0;
  const anythingSelected =
    description.trim() !== '' ||
    REPORT_PARTS.some(
      (part) => selected[part] && (part !== 'screenshot' || screenshot.status === 'captured')
    );

  const submit = async () => {
    const parts: Partial<Record<ReportPartName, Blob>> = {};
    for (const part of REPORT_PARTS) {
      if (!selected[part]) continue;
      if (part === 'screenshot') {
        if (screenshot.status === 'captured') parts.screenshot = screenshot.blob;
        continue;
      }
      parts[part] = new Blob([textParts[part as TextPartName]], {
        type: 'application/octet-stream',
      });
    }
    if (!accountCurrent(account)) {
      setSend({ status: 'failed', message: failureMessage(new AccountChangedError()) });
      return;
    }
    setSend({ status: 'sending', sent: 0, total: 1 });
    try {
      const receipt = await sendProblemReport(
        account,
        {
          description: redactDescription(description),
          appVersion: versionInfo?.version ?? '',
          parts,
        },
        upload,
        (sent, total) => {
          if (mounted.current) setSend({ status: 'sending', sent, total: Math.max(total, 1) });
        }
      );
      if (!mounted.current) return;
      upload.current = null;
      setSend({ status: 'sent', receipt });
      void queryClient.invalidateQueries({ queryKey: queryKeys.ownProblemReportsRoot() });
    } catch (error) {
      if (!mounted.current) return;
      // The report stays in this sheet, in memory only, so the person can send it again.
      setSend({ status: 'failed', message: failureMessage(error) });
    }
  };

  if (send.status === 'sent') {
    const { receipt } = send;
    const days = status?.retentionDays ?? 14;
    return (
      <ModalDialogShell
        isOpen
        title={t`Report sent`}
        closeLabel={t`Close`}
        onClose={onClose}
        maxWidthClass="max-w-lg"
      >
        <div className="space-y-4 px-4 py-5 sm:px-6">
          <p className="text-sm text-pearl-300">
            {t`Your report went only to this server. Quote this code to your server's administrator:`}
          </p>
          <div className="flex items-center gap-3">
            <code
              data-testid="problem-report-reference"
              className="rounded-md border border-noir-600 bg-noir-900 px-3 py-2 font-mono text-lg tracking-wider text-pearl-50"
            >
              {receipt.referenceCode}
            </code>
            <button
              type="button"
              onClick={() => {
                void copyText(receipt.referenceCode)
                  .then(() => setCopied(true))
                  .catch(() => undefined);
              }}
              className="min-h-11 rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800"
            >
              {copied ? t`Copied` : t`Copy`}
            </button>
          </div>
          <p className="text-xs text-pearl-500">
            {plural(days, {
              one: 'It is deleted automatically after # day. You can delete it sooner from Sent reports in Settings.',
              other:
                'It is deleted automatically after # days. You can delete it sooner from Sent reports in Settings.',
            })}
          </p>
          <div className="flex justify-end">
            <button
              type="button"
              onClick={onClose}
              className="min-h-11 rounded-md bg-crimson-600 px-4 text-sm font-medium text-pearl-50 hover:bg-crimson-500"
            >
              {t`Done`}
            </button>
          </div>
        </div>
      </ModalDialogShell>
    );
  }

  return (
    <ModalDialogShell
      isOpen
      title={origin === 'player_error' ? t`Report this problem` : t`Report a problem`}
      closeLabel={t`Close`}
      closeDisabled={sending}
      onClose={onClose}
      maxWidthClass="max-w-2xl"
    >
      <div className="flex min-h-0 flex-1 flex-col">
        <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-4 py-5 sm:px-6">
          <p className="text-sm text-pearl-400">
            {t`See exactly what will be sent, and switch off anything you'd rather keep. Nothing is sent until you press Send.`}
          </p>
          <div>
            <label
              htmlFor="problem-report-description"
              className="text-sm font-medium text-pearl-200"
            >
              {t`What happened?`}{' '}
              <span className="font-normal text-pearl-500">{t`(optional)`}</span>
            </label>
            <textarea
              id="problem-report-description"
              value={description}
              maxLength={MAX_DESCRIPTION}
              rows={3}
              disabled={sending}
              onChange={(event) => setDescription(event.target.value)}
              aria-describedby="problem-report-description-hint"
              className="mt-2 w-full rounded-md border border-noir-600 bg-noir-900 px-3 py-2 text-sm text-pearl-100 placeholder:text-pearl-600 focus:border-crimson-500 focus:outline-none"
              placeholder={t`For example: the video stopped after a minute and didn't come back.`}
            />
            <div className="mt-1 flex items-start justify-between gap-3 text-xs text-pearl-500">
              {/* The description is the only free text a report carries. */}
              <p id="problem-report-description-hint">
                {t`Don't include passwords or private details. Admins of your server can read this.`}
              </p>
              <p className="shrink-0 tabular-nums">
                {description.length} / {MAX_DESCRIPTION}
              </p>
            </div>
          </div>

          <ul
            className="divide-y divide-noir-700 rounded-lg border border-noir-700"
            aria-label={t`What will be sent`}
          >
            {REPORT_PARTS.map((part) => {
              const labelId = `problem-report-part-${part}`;
              const on = selected[part];
              const unavailable = part === 'screenshot' && screenshot.status === 'unsupported';
              const discreetDefault = discreet && (part === 'screenshot' || part === 'playback');
              return (
                <li key={part} className="px-4 py-3" data-testid={`problem-report-row-${part}`}>
                  <div className="flex items-start justify-between gap-4">
                    <div className="min-w-0">
                      <p id={labelId} className="text-sm text-pearl-100">
                        {partLabel(part)}
                      </p>
                      <p className="mt-0.5 text-xs text-pearl-500">{partHelp(part)}</p>
                      {discreetDefault ? (
                        <p className="mt-0.5 text-xs text-pearl-500">{t`Off to start with in discreet mode.`}</p>
                      ) : null}
                      {unavailable ? (
                        <p className="mt-0.5 text-xs text-pearl-500">
                          {t`This browser can't make a screenshot of the app.`}
                        </p>
                      ) : null}
                    </div>
                    <div className="flex shrink-0 items-center gap-3">
                      <button
                        type="button"
                        onClick={() => setViewing(viewing === part ? null : part)}
                        disabled={
                          unavailable || (part === 'screenshot' && screenshot.status !== 'captured')
                        }
                        aria-expanded={viewing === part}
                        aria-controls={`${labelId}-preview`}
                        className="min-h-11 rounded-md px-2 text-sm text-pearl-300 underline hover:text-pearl-100 disabled:no-underline disabled:opacity-40"
                      >
                        {viewing === part ? t`Hide` : t`View`}
                      </button>
                      <button
                        type="button"
                        role="switch"
                        aria-checked={on}
                        aria-labelledby={labelId}
                        disabled={sending || unavailable}
                        onClick={() =>
                          setSelected((current) => ({ ...current, [part]: !current[part] }))
                        }
                        className={`relative inline-flex h-7 w-12 flex-shrink-0 items-center rounded-full transition-colors duration-200 disabled:opacity-40 ${
                          on ? 'bg-crimson-600' : 'bg-noir-600'
                        }`}
                      >
                        <span
                          className={`inline-block h-4 w-4 transform rounded-full bg-pearl-50 transition-transform duration-200 ${
                            on
                              ? 'translate-x-6 rtl:-translate-x-6'
                              : 'translate-x-1 rtl:-translate-x-1'
                          }`}
                        />
                      </button>
                    </div>
                  </div>
                  {viewing === part ? (
                    <div id={`${labelId}-preview`} className="mt-3">
                      {part === 'screenshot' ? (
                        screenshot.status === 'captured' ? (
                          <div className="max-h-[60vh] overflow-auto rounded-md border border-noir-700 bg-black">
                            <img
                              src={screenshot.url}
                              width={screenshot.width}
                              height={screenshot.height}
                              alt={t`The screenshot that will be sent`}
                              className="max-w-none"
                            />
                          </div>
                        ) : (
                          <p className="text-xs text-pearl-500">{t`Making the screenshot…`}</p>
                        )
                      ) : (
                        <pre
                          data-testid={`problem-report-preview-${part}`}
                          className="max-h-72 overflow-auto whitespace-pre-wrap break-all rounded-md border border-noir-700 bg-noir-900 p-3 font-mono text-xs text-pearl-300"
                        >
                          {textParts[part as TextPartName]}
                        </pre>
                      )}
                    </div>
                  ) : null}
                </li>
              );
            })}
          </ul>
        </div>

        <footer className="shrink-0 space-y-3 border-t border-noir-700 px-4 py-4 sm:px-6">
          <p className="text-xs text-pearl-400" data-testid="problem-report-destination">
            {t`Sends only to your Velvet server. Nothing goes to the Velvet project or anyone else.`}
          </p>
          {send.status === 'failed' ? (
            <p role="alert" className="text-sm text-crimson-300">
              {send.message}
            </p>
          ) : null}
          {sending ? (
            <p role="status" className="text-xs text-pearl-400">
              {t`Sending… ${sendPercent}%`}
            </p>
          ) : null}
          <div className="flex justify-end gap-3">
            <button
              type="button"
              onClick={onClose}
              disabled={sending}
              className="min-h-11 rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
            >
              {t`Cancel`}
            </button>
            <button
              type="button"
              onClick={() => void submit()}
              disabled={sending || !anythingSelected || status?.enabled === false}
              className="min-h-11 rounded-md bg-crimson-600 px-4 text-sm font-medium text-pearl-50 hover:bg-crimson-500 disabled:opacity-50"
            >
              {sending ? t`Sending…` : t`Send`}
            </button>
          </div>
        </footer>
      </div>
    </ModalDialogShell>
  );
};

export default ProblemReportDialog;
