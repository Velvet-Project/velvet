import React from 'react';
import { t } from '@lingui/core/macro';
import { getFormattingLocale } from '../../../i18n/formattingLocale';
import type { ScanJob } from '../../../platform/admin/libraryScansApi';

const formatSize = (bytes: number, rate = false) => {
  const units = ['B', 'kB', 'MB', 'GB', 'TB', 'PB'];
  const index = Math.min(units.length - 1, Math.floor(Math.log10(Math.max(1, bytes)) / 3));
  const value = bytes / 1000 ** index;
  const number = value.toLocaleString(getFormattingLocale(), {
    maximumFractionDigits: value >= 100 ? 0 : 1,
  });
  return `${number} ${units[index]}${rate ? '/s' : ''}`;
};

const timeLeft = (seconds: number) => {
  const unit = (amount: number, name: string) =>
    amount.toLocaleString(getFormattingLocale(), {
      style: 'unit',
      unit: name,
      unitDisplay: 'narrow',
    });
  const minutes = Math.ceil(seconds / 60);
  if (minutes < 60) return unit(minutes, 'minute');
  const hours = Math.floor(minutes / 60);
  if (hours < 24)
    return [unit(hours, 'hour'), minutes % 60 ? unit(minutes % 60, 'minute') : ''].join(' ').trim();
  return [unit(Math.floor(hours / 24), 'day'), hours % 24 ? unit(hours % 24, 'hour') : '']
    .join(' ')
    .trim();
};

interface Props {
  progress: NonNullable<ScanJob['verification']>;
  discovering: boolean;
  sampledAt: number;
  elapsed: string;
}

const ScanVerification = ({ progress, discovering, sampledAt, elapsed }: Props) => {
  const { knownFiles, verifiedFiles, remainingBytes, bytesPerSecond, estimatedSeconds, restarted } =
    progress;
  const locale = getFormattingLocale();
  const verified = Math.min(verifiedFiles, knownFiles);
  const ratio = verified / knownFiles;
  const percent = Math.floor((verified * 100) / knownFiles) / 100;
  const eta =
    estimatedSeconds && bytesPerSecond > 0 && remainingBytes > 0 ? estimatedSeconds : undefined;
  const finish = eta ? new Date(sampledAt + eta * 1000) : undefined;
  const finishTime =
    finish && Number.isFinite(finish.getTime()) ? (
      <time dateTime={finish.toISOString()}>
        {finish.toLocaleString(locale, {
          month: 'short',
          day: 'numeric',
          hour: 'numeric',
          minute: '2-digit',
        })}
      </time>
    ) : null;
  const amount = verified.toLocaleString(locale);
  const total = knownFiles.toLocaleString(locale);
  return (
    <div className="space-y-3 px-4 py-4">
      <div>
        <div className="mb-2 flex items-baseline justify-between gap-3 text-sm font-medium tabular-nums text-pearl-100">
          <span>{t`${amount} of ${total} known files verified`}</span>
          <span className="text-crimson-300">
            {percent.toLocaleString(locale, { style: 'percent' })}
          </span>
        </div>
        <div
          role="progressbar"
          aria-label={t`Known files verified`}
          aria-valuemin={0}
          aria-valuenow={verified}
          aria-valuemax={knownFiles}
          className="h-1.5 overflow-hidden rounded-full bg-noir-700"
        >
          <div
            className="h-full rounded-full bg-crimson-400"
            style={{ width: `${ratio * 100}%` }}
          />
        </div>
      </div>
      <dl className="grid grid-cols-2 gap-x-4 gap-y-3 tabular-nums sm:grid-cols-4">
        {[
          [t`Data left to read`, formatSize(remainingBytes)],
          [t`Read speed`, bytesPerSecond > 0 ? formatSize(bytesPerSecond, true) : '—'],
          [t`Estimated time left`, eta ? timeLeft(eta) : '—', finishTime],
          [t`Elapsed`, elapsed],
        ].map(([label, value, detail]) => (
          <div key={String(label)}>
            <dt className="text-xs text-pearl-400">{label}</dt>
            <dd className="mt-1 font-medium text-pearl-100">
              <bdi>{value}</bdi>
            </dd>
            {detail ? <dd className="mt-0.5 text-xs text-pearl-400">{detail}</dd> : null}
          </div>
        ))}
      </dl>
      <p className="text-xs leading-5 text-pearl-400">
        {remainingBytes > 0 && !bytesPerSecond
          ? t`Waiting for a steady read speed.`
          : discovering
            ? t`Estimates may change as more files are found.`
            : t`Estimates use up to five minutes of recent reads.`}
        {restarted ? ' ' + t`After a restart, verified files and elapsed time carry over.` : null}
      </p>
    </div>
  );
};

export default ScanVerification;
