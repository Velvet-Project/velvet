import AdminFields, { AdminTableFrame } from './AdminFields';
import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import { plural, t } from '@lingui/core/macro';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  useAccountKey,
  useAccountQueries,
  type AccountKey,
} from '../../../platform/query/accountQueries';
import { captureAccount } from '../../../modules/user-data/accountState';
import {
  deleteAllProblemReportsMutation,
  deleteProblemReportMutation,
  ADMIN_PROBLEM_REPORTS_ROOT,
  downloadProblemReportBundle,
  forgetProblemReportAdminQueries,
  problemReportQuery,
  problemReportTextPartQuery,
  problemReportsQuery,
  readProblemReportScreenshot,
  saveProblemReportSettingsMutation,
  type ProblemReportDetail,
  type ProblemReportPartName,
  type ProblemReportSettings,
  type ProblemReportSnapshotSection,
} from '../../../platform/admin/problemReportsApi';
import ModalDialogShell from '../../../components/ModalDialogShell';
import AdminErrorNotice from './AdminErrorNotice';

const SECTIONS: ProblemReportSnapshotSection[] = ['server', 'jobs', 'serverErrors', 'sessions'];

const partLabel = (part: string): string => {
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
    default:
      return part;
  }
};

const sectionLabel = (section: ProblemReportSnapshotSection): string => {
  switch (section) {
    case 'server':
      return t`Server version and health`;
    case 'jobs':
      return t`Job queue`;
    case 'serverErrors':
      return t`Server errors for this client`;
    case 'sessions':
      return t`Playback sessions`;
  }
};

const formatBytes = (bytes: number): string =>
  bytes >= 1 << 20
    ? `${(bytes / (1 << 20)).toFixed(1)} MiB`
    : `${Math.max(1, Math.round(bytes / 1024))} KiB`;

const formatTime = (value: string): string => {
  try {
    return new Date(value).toLocaleString(getFormattingLocale(), {
      dateStyle: 'medium',
      timeStyle: 'short',
    });
  } catch {
    return value;
  }
};

const inputClass =
  'min-h-11 rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 focus:border-crimson-500 focus:outline-none';
const buttonClass =
  'min-h-11 rounded-md border border-noir-600 px-3 text-sm text-pearl-200 transition-colors hover:bg-noir-800 disabled:opacity-50';

// A valid retention applies once typing pauses (or the field is left); an invalid one says why
// and is never sent. Everything else in Settings applies as it changes too.
const RETENTION_APPLY_MS = 600;

const SettingsForm: React.FC<{
  settings: ProblemReportSettings;
  usage: { reports: number; bytes: number };
}> = ({ settings, usage }) => {
  const [retention, setRetention] = useState(String(settings.retentionDays));
  // The retention the latest change asks for, until the server holds it: what a new edit is
  // compared with (not the confirmed value, which an older save may still be about to change).
  const [queuedRetention, setQueuedRetention] = useState<number | null>(null);
  // Every keystroke is a new input revision; the field follows the server again only when nothing
  // was typed since the last edit was applied, so an older answer never replaces newer input.
  const inputRevision = useRef(0);
  const appliedRevision = useRef(0);
  useEffect(() => {
    if (queuedRetention === null && inputRevision.current === appliedRevision.current)
      setRetention(String(settings.retentionDays));
  }, [settings.retentionDays, queuedRetention]);
  const save = useAdminMutation(saveProblemReportSettingsMutation);
  // Each change is applied on top of every other one not yet confirmed, one save at a time: the
  // switch and the retention never send each other's old value.
  const server = useRef(settings);
  useEffect(() => {
    server.current = settings;
  }, [settings]);
  const unsaved = useRef<Partial<ProblemReportSettings>>({});
  const queue = useRef<Promise<void>>(Promise.resolve());
  const { mutateAsync } = save;
  const change = useCallback(
    (field: Partial<ProblemReportSettings>) => {
      const token = captureAccount();
      unsaved.current = { ...unsaved.current, ...field };
      if (field.retentionDays !== undefined) setQueuedRetention(field.retentionDays);
      queue.current = queue.current.then(async () => {
        const body = { ...server.current, ...unsaved.current };
        const settle = (held: ProblemReportSettings) => {
          // Changes this save carried are settled; one made while it was in flight stays.
          for (const key of Object.keys(unsaved.current) as (keyof ProblemReportSettings)[]) {
            if (unsaved.current[key] === held[key]) delete unsaved.current[key];
          }
          if (unsaved.current.retentionDays === undefined) setQueuedRetention(null);
        };
        try {
          const saved = await mutateAsync({ token, settings: body });
          server.current = saved;
          settle(saved);
        } catch {
          // The error notice says so; the refused change is not sent again by the next one.
          settle(body);
        }
      });
    },
    [mutateAsync]
  );
  const days = Number(retention);
  const retentionValid =
    retention.trim() !== '' && Number.isInteger(days) && days >= 1 && days <= 90;
  const pending = retentionValid && days !== (queuedRetention ?? settings.retentionDays);
  const apply = useCallback(() => {
    if (!pending) return;
    appliedRevision.current = inputRevision.current;
    change({ retentionDays: days });
  }, [pending, days, change]);
  useEffect(() => {
    if (!pending) return;
    const timer = setTimeout(apply, RETENTION_APPLY_MS);
    return () => clearTimeout(timer);
  }, [pending, apply]);
  // One named value, so every locale's plural branches carry the same placeholder.
  const storedSize = formatBytes(usage.bytes);
  return (
    <div className="space-y-4 rounded-lg border border-noir-700 bg-noir-850 p-4">
      <div className="flex min-h-[44px] items-center justify-between gap-4">
        <div>
          <p id="accept-problem-reports" className="text-sm text-pearl-200">
            {t`Accept problem reports`}
          </p>
          <p className="mt-0.5 text-xs text-pearl-500">
            {t`People can send a report from Settings → Help in their app. Turned off, no app offers it.`}
          </p>
        </div>
        <button
          type="button"
          role="switch"
          aria-checked={settings.enabled}
          aria-labelledby="accept-problem-reports"
          disabled={save.isPending}
          onClick={() => change({ enabled: !(unsaved.current.enabled ?? settings.enabled) })}
          className={`relative inline-flex h-7 w-12 flex-shrink-0 items-center rounded-full transition-colors duration-200 ${
            settings.enabled ? 'bg-crimson-600' : 'bg-noir-600'
          }`}
        >
          <span
            className={`inline-block h-4 w-4 transform rounded-full bg-pearl-50 transition-transform duration-200 ${
              settings.enabled
                ? 'translate-x-6 rtl:-translate-x-6'
                : 'translate-x-1 rtl:-translate-x-1'
            }`}
          />
        </button>
      </div>
      <div className="flex flex-wrap items-end gap-3">
        <label className="flex flex-col gap-1 text-sm text-pearl-200">
          {t`Delete reports after (days)`}
          <input
            type="number"
            inputMode="numeric"
            min={1}
            max={90}
            value={retention}
            onChange={(event) => {
              inputRevision.current++;
              setRetention(event.target.value);
            }}
            onBlur={apply}
            onKeyDown={(event) => {
              if (event.key === 'Enter') apply();
            }}
            aria-invalid={!retentionValid}
            aria-describedby="problem-report-retention-help problem-report-retention-error"
            className={`${inputClass} w-28`}
          />
        </label>
        <p role="status" className="min-h-11 py-3 text-xs text-pearl-500">
          {save.isPending ? t`Saving…` : save.isSuccess && !pending ? t`Saved` : ''}
        </p>
        <p id="problem-report-retention-error" className="w-full text-xs text-crimson-300">
          {retentionValid ? '' : t`Enter a whole number of days from 1 to 90.`}
        </p>
        <p id="problem-report-retention-help" className="w-full text-xs text-pearl-500">
          {t`1 to 90 days. A new period applies to reports received from now on.`}{' '}
          {plural(usage.reports, {
            one: `# report stored, ${storedSize}.`,
            other: `# reports stored, ${storedSize}.`,
          })}
        </p>
      </div>
      {save.isError ? (
        <AdminErrorNotice compact summary={t`The settings couldn't be saved.`} />
      ) : null}
    </div>
  );
};

interface EntryRow {
  time: string;
  event: string;
  details: string;
}

const detailText = (fields: Record<string, unknown>): string =>
  Object.keys(fields)
    .sort()
    .map((name) => `${name}=${String(fields[name])}`)
    .join(' ');

/**
 * A logs or errors part's structured entries as rows (time, event, details), or null for any
 * other part or one that does not read. Every value is typed: no row holds free text.
 */
function entryRows(part: ProblemReportPartName, content: string): EntryRow[] | null {
  if (part !== 'logs' && part !== 'errors') return null;
  let entries: unknown;
  try {
    entries = (JSON.parse(content) as { entries?: unknown }).entries;
  } catch {
    return null;
  }
  if (!Array.isArray(entries)) return null;
  return entries.map((raw) => {
    const entry = (raw ?? {}) as Record<string, unknown>;
    if (part === 'logs')
      return {
        time: String(entry.time ?? ''),
        event: [entry.level, entry.event].filter(Boolean).join(' '),
        details: detailText((entry.fields ?? {}) as Record<string, unknown>),
      };
    const { time, source, code, ...rest } = entry;
    return {
      time: String(time ?? ''),
      event: [source, code].filter(Boolean).join(' '),
      details: detailText(rest),
    };
  });
}

// Entries are seconds apart: the time with its seconds.
const formatEntryTime = (value: string): string => {
  const time = new Date(value);
  return Number.isNaN(time.getTime())
    ? value
    : time.toLocaleString(getFormattingLocale(), { dateStyle: 'short', timeStyle: 'medium' });
};

const EntryTable: React.FC<{ rows: EntryRow[]; label: string }> = ({ rows, label }) => {
  if (rows.length === 0) return <p className="text-xs text-pearl-500">{t`None`}</p>;
  return (
    <div className="max-h-96 overflow-auto rounded-md border border-noir-700 bg-noir-900">
      <table aria-label={label} className="w-full text-start font-mono text-xs text-pearl-300">
        <thead className="sticky top-0 bg-noir-850 text-pearl-400">
          <tr>
            <th scope="col" className="px-3 py-2 font-medium">
              {t`Time`}
            </th>
            <th scope="col" className="px-3 py-2 font-medium">
              {t`Event`}
            </th>
            <th scope="col" className="px-3 py-2 font-medium">
              {t`Details`}
            </th>
          </tr>
        </thead>
        <tbody className="divide-y divide-noir-800">
          {rows.map((row, index) => (
            <tr key={`${row.time}-${index}`} className="align-top">
              <td className="whitespace-nowrap px-3 py-1.5">{formatEntryTime(row.time)}</td>
              <td className="whitespace-nowrap px-3 py-1.5 text-pearl-200">{row.event}</td>
              <td className="break-all px-3 py-1.5">{row.details}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
};

const TextPart: React.FC<{
  account: AccountKey;
  reportId: string;
  part: ProblemReportPartName;
}> = ({ account, reportId, part }) => {
  const content = useQuery(problemReportTextPartQuery(account, reportId, part));
  if (content.isLoading) return <p className="text-xs text-pearl-500">{t`Loading…`}</p>;
  if (content.isError) return <AdminErrorNotice compact summary={t`This part couldn't be read.`} />;
  // Logs and errors are structured entries: shown as a table.
  const rows = entryRows(part, content.data ?? '');
  if (rows) return <EntryTable rows={rows} label={partLabel(part)} />;
  return (
    <pre className="max-h-96 overflow-auto whitespace-pre-wrap break-all rounded-md border border-noir-700 bg-noir-900 p-3 font-mono text-xs text-pearl-300">
      {content.data}
    </pre>
  );
};

const ScreenshotPart: React.FC<{ reportId: string }> = ({ reportId }) => {
  const [url, setUrl] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let active = true;
    let objectUrl: string | null = null;
    readProblemReportScreenshot(captureAccount(), reportId)
      .then((blob) => {
        if (!active) return;
        objectUrl = URL.createObjectURL(blob);
        setUrl(objectUrl);
      })
      .catch(() => {
        if (active) setFailed(true);
      });
    return () => {
      active = false;
      if (objectUrl) URL.revokeObjectURL(objectUrl);
    };
  }, [reportId]);
  if (failed) return <AdminErrorNotice compact summary={t`The screenshot couldn't be read.`} />;
  if (!url) return <p className="text-xs text-pearl-500">{t`Loading…`}</p>;
  return (
    <div className="max-h-[70vh] overflow-auto rounded-md border border-noir-700 bg-black">
      <img src={url} alt={t`The screenshot the person sent`} className="max-w-none" />
    </div>
  );
};

const SnapshotView: React.FC<{ snapshot: ProblemReportDetail['snapshot'] }> = ({ snapshot }) => {
  if (!snapshot) return <p className="text-xs text-pearl-500">{t`No server snapshot.`}</p>;
  return (
    <dl className="grid gap-3 text-xs text-pearl-300 sm:grid-cols-2">
      {snapshot.server ? (
        <div>
          <dt className="font-medium text-pearl-200">{sectionLabel('server')}</dt>
          <dd className="mt-1 space-y-0.5">
            <p>{t`Version ${snapshot.server.version}`}</p>
            {Object.entries(snapshot.server.health).map(([component, state]) => (
              <p key={component}>
                {component}: {state}
              </p>
            ))}
            {snapshot.server.pausedHardwareDevices > 0 ? (
              <p>{t`Paused GPUs: ${snapshot.server.pausedHardwareDevices}`}</p>
            ) : null}
          </dd>
        </div>
      ) : null}
      {snapshot.jobs ? (
        <div>
          <dt className="font-medium text-pearl-200">{sectionLabel('jobs')}</dt>
          <dd className="mt-1 space-y-0.5">
            <p>
              {snapshot.jobs.paused ? t`Background work paused` : t`Background work running`} ·{' '}
              {snapshot.jobs.mode}
            </p>
            {snapshot.jobs.counts.map((count) => (
              <p key={`${count.type}-${count.status}`}>
                {count.type} {count.status}: {count.count}
              </p>
            ))}
            {snapshot.jobs.oldestQueuedSeconds > 0 ? (
              <p>{t`Oldest queued: ${Math.round(snapshot.jobs.oldestQueuedSeconds / 60)} min`}</p>
            ) : null}
            {snapshot.jobs.failedLastHour.map((failure) => (
              <p key={`${failure.type}-${failure.code}`} className="text-crimson-300">
                {t`Failed in the last hour: ${failure.type} ${failure.code} × ${failure.count}`}
              </p>
            ))}
          </dd>
        </div>
      ) : null}
      <div>
        <dt className="font-medium text-pearl-200">{sectionLabel('serverErrors')}</dt>
        <dd className="mt-1 space-y-0.5">
          {snapshot.serverErrors.length === 0 ? <p>{t`None`}</p> : null}
          {snapshot.serverErrors.map((error) => (
            <p key={`${error.requestId}-${error.at}`} className="break-all font-mono">
              {formatTime(error.at)} {error.status} {error.code ?? ''} {error.route} ·{' '}
              {error.requestId}
            </p>
          ))}
        </dd>
      </div>
      <div>
        <dt className="font-medium text-pearl-200">{sectionLabel('sessions')}</dt>
        <dd className="mt-1 space-y-0.5">
          {snapshot.sessions.length === 0 ? <p>{t`None named`}</p> : null}
          {snapshot.sessions.map((session) => (
            <p key={session.sessionId} className="break-all font-mono">
              {session.sessionId}:{' '}
              {session.found
                ? [
                    session.status,
                    session.intent,
                    session.executor,
                    session.executorDevice,
                    session.failureCode,
                  ]
                    .filter(Boolean)
                    .join(' · ')
                : t`ended or not this person's`}
            </p>
          ))}
        </dd>
      </div>
      {snapshot.droppedParts && snapshot.droppedParts.length > 0 ? (
        <div className="sm:col-span-2 text-crimson-300">
          {t`Left out because they failed the server's checks: ${snapshot.droppedParts.map(partLabel).join(', ')}`}
        </div>
      ) : null}
    </dl>
  );
};

const ReportDetail: React.FC<{ account: AccountKey; reportId: string; onDeleted: () => void }> = ({
  account,
  reportId,
  onDeleted,
}) => {
  const report = useQuery(problemReportQuery(account, reportId));
  const [viewing, setViewing] = useState<string | null>(null);
  const [sections, setSections] = useState<ProblemReportSnapshotSection[]>(SECTIONS);
  const [downloading, setDownloading] = useState(false);
  const [downloadFailed, setDownloadFailed] = useState(false);
  const remove = useAdminMutation(deleteProblemReportMutation, { onSuccess: onDeleted });
  if (report.isLoading)
    return <p role="status" className="text-sm text-pearl-500">{t`Loading report…`}</p>;
  if (report.isError || !report.data)
    return (
      <div className="space-y-3">
        <AdminErrorNotice summary={t`This report couldn't be read.`} />
        <button type="button" className={buttonClass} onClick={() => void report.refetch()}>
          {t`Try again`}
        </button>
      </div>
    );
  const detail = report.data;
  const failureCode = detail.failureCode ?? 'unknown';
  return (
    <div className="space-y-5 break-words" data-testid="problem-report-detail">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <p className="text-xs text-pearl-500">
            {t`Received ${formatTime(detail.createdAt)} from ${detail.platform} ${detail.appVersion}. Account ${detail.account}. Deleted ${formatTime(detail.expiresAt)}.`}
          </p>
          {detail.serverRedactions > 0 ? (
            <p className="mt-1 text-xs text-crimson-300">
              {plural(detail.serverRedactions, {
                one: 'The server removed # item the app should have removed: a client bug to fix.',
                other:
                  'The server removed # items the app should have removed: a client bug to fix.',
              })}
            </p>
          ) : null}
        </div>
        <button
          type="button"
          disabled={remove.isPending}
          onClick={() => {
            const token = captureAccount();
            if (window.confirm(t`Delete report ${detail.referenceCode}? This can't be undone.`))
              remove.mutate({ token, reportId: detail.id });
          }}
          className={`${buttonClass} text-crimson-300`}
        >
          {t`Delete`}
        </button>
      </div>

      <div>
        <h4 className="text-sm font-medium text-pearl-200">{t`What happened`}</h4>
        <p className="mt-1 whitespace-pre-wrap text-sm text-pearl-300">
          {detail.description || <span className="text-pearl-500">{t`No description.`}</span>}
        </p>
      </div>

      <div>
        <h4 className="text-sm font-medium text-pearl-200">{t`Parts`}</h4>
        {detail.parts.length === 0 ? (
          <p className="mt-1 text-xs text-pearl-500">{t`None sent.`}</p>
        ) : null}
        <ul className="mt-2 divide-y divide-noir-700 rounded-md border border-noir-700">
          {detail.parts.map((part) => (
            <li key={part.name} className="px-3 py-2">
              <div className="flex items-center justify-between gap-3">
                <span className="text-sm text-pearl-200">
                  {partLabel(part.name)}{' '}
                  <span className="text-xs text-pearl-500">{formatBytes(part.bytes)}</span>
                </span>
                <button
                  type="button"
                  aria-expanded={viewing === part.name}
                  onClick={() => setViewing(viewing === part.name ? null : part.name)}
                  className="min-h-11 px-2 text-sm text-pearl-300 underline hover:text-pearl-100"
                >
                  {viewing === part.name ? t`Hide` : t`View`}
                </button>
              </div>
              {viewing === part.name ? (
                <div className="mt-2">
                  {part.name === 'screenshot' ? (
                    <ScreenshotPart reportId={detail.id} />
                  ) : (
                    <TextPart account={account} reportId={detail.id} part={part.name} />
                  )}
                </div>
              ) : null}
            </li>
          ))}
        </ul>
      </div>

      <div>
        <h4 className="text-sm font-medium text-pearl-200">{t`The server when the report arrived`}</h4>
        <div className="mt-2">
          <SnapshotView snapshot={detail.snapshot} />
        </div>
      </div>

      {detail.state === 'ready' ? (
        <fieldset className="space-y-2 border-t border-noir-700 pt-4">
          <legend className="text-sm font-medium text-pearl-200">{t`Download`}</legend>
          <p className="text-xs text-pearl-500">
            {t`A zip of the report's parts and the server sections you choose. Velvet never sends it anywhere; sharing it is up to you.`}
          </p>
          <div className="flex flex-wrap gap-x-4 gap-y-1">
            {SECTIONS.map((section) => (
              <label
                key={section}
                className="flex min-h-11 items-center gap-2 text-sm text-pearl-300"
              >
                <input
                  type="checkbox"
                  checked={sections.includes(section)}
                  onChange={(event) =>
                    setSections((current) =>
                      event.target.checked
                        ? [...current, section]
                        : current.filter((item) => item !== section)
                    )
                  }
                />
                {sectionLabel(section)}
              </label>
            ))}
          </div>
          <button
            type="button"
            disabled={downloading}
            onClick={() => {
              setDownloading(true);
              setDownloadFailed(false);
              downloadProblemReportBundle(
                captureAccount(),
                detail.id,
                detail.referenceCode,
                sections
              )
                .catch(() => setDownloadFailed(true))
                .finally(() => setDownloading(false));
            }}
            className={buttonClass}
          >
            {downloading ? t`Preparing…` : t`Download zip`}
          </button>
          {downloadFailed ? (
            <AdminErrorNotice compact summary={t`The download couldn't be made.`} />
          ) : null}
        </fieldset>
      ) : (
        <p className="text-xs text-pearl-500">{t`This report failed on arrival (${failureCode}); there is nothing to download.`}</p>
      )}
      {remove.isError ? (
        <AdminErrorNotice compact summary={t`The report couldn't be deleted.`} />
      ) : null}
    </div>
  );
};

/** Admin → Problem reports: reports people sent to this server, settings, review. */
const ProblemReportsAdmin: React.FC = () => {
  const queryClient = useQueryClient();
  const account = useAccountKey();
  useAccountQueries(ADMIN_PROBLEM_REPORTS_ROOT);
  // Leaving the page (or losing administrator access, which hides it) drops every report read.
  useEffect(() => () => forgetProblemReportAdminQueries(queryClient), [queryClient]);
  const pages = useInfiniteQuery({ ...problemReportsQuery(account), enabled: !!account.subject });
  const first = pages.data?.pages[0];
  const reports = pages.data?.pages.flatMap((page) => page.reports) ?? [];
  const page = {
    data: first ? { ...first, reports } : undefined,
    isLoading: pages.isLoading,
    isError: pages.isError,
  };
  // The report open belongs to the account that opened it: after any account change it is
  // closed at once, and its detail (keyed by account) unmounts with its screenshot's blob URL.
  const [choice, setChoice] = useState<{ id: string; account: AccountKey } | null>(null);
  const selected =
    choice && choice.account.epoch === account.epoch && choice.account.subject === account.subject
      ? choice.id
      : null;
  const openReport = reports.find((report) => report.id === selected);
  const setSelected = (id: string | null) => setChoice(id ? { id, account } : null);
  const removeAll = useAdminMutation(deleteAllProblemReportsMutation, {
    onSuccess: () => setSelected(null),
  });

  return (
    <section id="problem-reports" className="admin-section-anchor space-y-6">
      <div>
        <h2 className="text-lg font-semibold text-pearl-50">{t`Problem reports`}</h2>
        <p className="mt-1 max-w-2xl text-sm text-pearl-500">
          {t`Reports people sent from their apps to this server, and to nowhere else. Each holds only typed values and a description redacted on the device and again by the server, names its sender only by an anonymous account, and is deleted when its time is up.`}
        </p>
      </div>
      {page.isError ? <AdminErrorNotice summary={t`Problem reports couldn't be loaded.`} /> : null}
      {page.data ? <SettingsForm settings={page.data.settings} usage={page.data.usage} /> : null}

      {page.isLoading ? (
        <p role="status" className="text-sm text-pearl-500">{t`Loading problem reports…`}</p>
      ) : null}
      {page.data ? (
        page.data.reports.length === 0 ? (
          <p className="text-sm text-pearl-400">{t`No problem reports.`}</p>
        ) : (
          <div className="space-y-3">
            <div className="flex justify-end">
              <button
                type="button"
                disabled={removeAll.isPending}
                onClick={() => {
                  const token = captureAccount();
                  if (window.confirm(t`Delete every problem report? This can't be undone.`))
                    removeAll.mutate({ token });
                }}
                className={`${buttonClass} text-crimson-300`}
              >
                {t`Delete all`}
              </button>
            </div>
            <AdminTableFrame className="overflow-x-auto rounded-lg border border-noir-700">
              <table className="w-full text-start text-sm">
                <thead className="bg-noir-850 text-xs text-pearl-400">
                  <tr>
                    <th scope="col" className="px-3 py-2 font-medium">{t`Reference`}</th>
                    <AdminFields
                      labels={[t`Received`, t`App`, t`Account`, t`Parts`, t`Server removed`]}
                    >
                      <th scope="col" className="px-3 py-2 font-medium">{t`Received`}</th>
                      <th scope="col" className="px-3 py-2 font-medium">{t`App`}</th>
                      <th scope="col" className="px-3 py-2 font-medium">{t`Account`}</th>
                      <th scope="col" className="px-3 py-2 font-medium">{t`Parts`}</th>
                      <th scope="col" className="px-3 py-2 font-medium">{t`Server removed`}</th>
                    </AdminFields>
                  </tr>
                </thead>
                <tbody className="divide-y divide-noir-700">
                  {page.data.reports.map((report) => (
                    <tr
                      key={report.id}
                      className={selected === report.id ? 'bg-noir-800' : undefined}
                    >
                      <td className="px-3 py-2">
                        <button
                          type="button"
                          aria-haspopup="dialog"
                          onClick={() => setSelected(report.id)}
                          className="min-h-11 whitespace-nowrap font-mono text-crimson-300 underline underline-offset-4 hover:text-pearl-50 focus-visible:ring-2 focus-visible:ring-crimson-400"
                        >
                          {report.referenceCode}
                        </button>
                        {report.state === 'failed' ? (
                          <span className="ms-2 text-xs text-crimson-300">{t`failed`}</span>
                        ) : null}
                      </td>
                      <AdminFields
                        labels={[t`Received`, t`App`, t`Account`, t`Parts`, t`Server removed`]}
                      >
                        <td className="px-3 py-2 text-pearl-300">{formatTime(report.createdAt)}</td>
                        <td className="px-3 py-2 text-pearl-300">
                          {report.platform} {report.appVersion}
                        </td>
                        <td className="px-3 py-2 font-mono text-xs text-pearl-400">
                          {report.account}
                        </td>
                        <td className="px-3 py-2 text-pearl-300">
                          {report.parts.map((part) => partLabel(part.name)).join(', ') ||
                            (report.hasDescription ? t`Description only` : '—')}
                        </td>
                        <td
                          className={`px-3 py-2 ${report.serverRedactions > 0 ? 'text-crimson-300' : 'text-pearl-400'}`}
                        >
                          {report.serverRedactions}
                        </td>
                      </AdminFields>
                    </tr>
                  ))}
                </tbody>
              </table>
            </AdminTableFrame>
            {pages.hasNextPage ? (
              <button
                type="button"
                disabled={pages.isFetchingNextPage}
                onClick={() => void pages.fetchNextPage()}
                className={buttonClass}
              >
                {pages.isFetchingNextPage ? t`Loading…` : t`Load more`}
              </button>
            ) : null}
            {openReport ? (
              <ModalDialogShell
                key={`${account.epoch}:${account.subject}:${openReport.id}`}
                isOpen
                title={openReport.referenceCode}
                closeLabel={t`Close`}
                maxWidthClass="max-w-4xl"
                onClose={() => setSelected(null)}
              >
                <div className="min-h-0 overflow-y-auto overscroll-contain p-4 sm:p-6">
                  <ReportDetail
                    account={account}
                    reportId={openReport.id}
                    onDeleted={() => setSelected(null)}
                  />
                </div>
              </ModalDialogShell>
            ) : null}
          </div>
        )
      ) : null}
      {removeAll.isError ? (
        <AdminErrorNotice compact summary={t`The reports couldn't be deleted.`} />
      ) : null}
    </section>
  );
};

export default ProblemReportsAdmin;
