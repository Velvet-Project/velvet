import React, { useState } from 'react';
import { plural, t } from '@lingui/core/macro';
import {
  ArrowTopRightOnSquareIcon,
  ClipboardDocumentIcon,
  ExclamationTriangleIcon,
} from '@heroicons/react/24/outline';

import { isRetiredProviderAlias, type SavedProviderAlias } from '../utils/providerAliases';
import ModalDialogShell from './ModalDialogShell';
import PolicyImage from './PolicyImage';
import { useClientPolicy } from '../app/context/ClientPolicyProvider';
import { copyText } from '../utils/copyText';

const statusOrder: Record<string, number> = { current: 0, merged: 1, deleted: 2, unknown: 3 };

const shortProviderId = (id: string): string => (id.length > 12 ? `${id.slice(0, 8)}…` : id);

const recordLabel = (alias: SavedProviderAlias): string => {
  const name = alias.name?.trim() ?? '';
  const disambiguation = alias.disambiguation?.trim() ?? '';
  if (!name)
    return alias.namespace === 'babepedia' || alias.namespace === 'boobpedia'
      ? alias.externalId.replaceAll('_', ' ').trim()
      : '';
  return disambiguation ? `${name} (${disambiguation})` : name;
};

const providerPage = (url: string | undefined): string => {
  if (!url) return '';
  try {
    const parsed = new URL(url);
    return parsed.protocol === 'https:' || parsed.protocol === 'http:' ? parsed.toString() : '';
  } catch {
    return '';
  }
};

/**
 * What an ID that is not the current record is, in one short line: where the
 * provider redirects it, that it was deleted, or that nothing is known of it yet. The name, which
 * the current record already shows, is left out.
 */
const otherIdLine = (alias: SavedProviderAlias, providerName: string): string => {
  const id = shortProviderId(alias.externalId);
  const target = alias.mergedIntoExternalId ?? '';
  if (target) return t`${id} → ${shortProviderId(target)} (redirected)`;
  if (alias.status === 'deleted') return t`${id} deleted on ${providerName}`;
  return t`${id}, no details from ${providerName} yet`;
};

type CopyState = { externalId: string; failed: boolean } | null;

interface ProviderRecordThumbnailProps {
  alias: SavedProviderAlias;
  providerName: string;
  imagesAllowed: boolean;
  onView: (alias: SavedProviderAlias, alt: string) => void;
  /** 48 px beside a current record; 32 px on a compact redirected-ID line. */
  small?: boolean;
}

/**
 * The image already imported from one provider record: a 48 px thumbnail through
 * PolicyImage, lazily loaded at a reserved size so nothing shifts, opening larger on click. With
 * no image, or images blocked by the client policy, the record's initial letter stands in and
 * nothing loads.
 */
const ProviderRecordThumbnail: React.FC<ProviderRecordThumbnailProps> = ({
  alias,
  providerName,
  imagesAllowed,
  onView,
  small = false,
}) => {
  const name = recordLabel(alias) || shortProviderId(alias.externalId);
  const alt = t`${name} on ${providerName}`;
  const pixels = small ? 32 : 48;
  const box = `${small ? 'h-8 w-8 text-xs' : 'h-12 w-12 text-sm'} shrink-0 overflow-hidden rounded bg-noir-800`;
  if (alias.imageUrl && imagesAllowed) {
    return (
      <button
        type="button"
        data-testid={`provider-id-thumbnail-${alias.externalId}`}
        onClick={() => onView(alias, alt)}
        aria-label={t`View larger image: ${alt}`}
        className={`${box} focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400`}
      >
        <PolicyImage
          src={alias.imageUrl}
          allowed={imagesAllowed}
          alt={alt}
          width={pixels}
          height={pixels}
          loading="lazy"
          decoding="async"
          className="h-full w-full object-cover"
        />
      </button>
    );
  }
  return (
    <span
      aria-hidden="true"
      data-testid={`provider-id-thumbnail-${alias.externalId}`}
      className={`${box} flex items-center justify-center font-medium text-pearl-500`}
    >
      {name.slice(0, 1).toUpperCase()}
    </span>
  );
};

interface ProviderIdCopyProps {
  providerName: string;
  externalId: string;
  copyState: CopyState;
  onCopy: () => void;
}

// Each control's accessible name starts with its visible words (WCAG 2.5.3);
// the context a screen reader needs follows in visually hidden text.
const ProviderIdCopy: React.FC<ProviderIdCopyProps> = ({
  providerName,
  externalId,
  copyState,
  onCopy,
}) => (
  <span className="flex flex-wrap items-center gap-x-2">
    <bdi dir="ltr" title={externalId} className="font-mono text-xs text-pearl-400">
      {shortProviderId(externalId)}
    </bdi>
    <button
      type="button"
      onClick={onCopy}
      className="min-h-[44px] rounded-md px-2 text-xs text-pearl-300 underline underline-offset-2 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
    >
      {t`Copy ID`}
      <span className="sr-only">
        , {providerName} <bdi dir="ltr">{externalId}</bdi>
      </span>
    </button>
    {copyState?.externalId === externalId &&
      (copyState.failed ? (
        <span role="alert" className="break-all text-xs text-amber-300">
          {t`Could not copy. The full ID is ${externalId}`}
        </span>
      ) : (
        <span role="status" className="text-xs text-emerald-300">
          {t`Copied`}
        </span>
      ))}
  </span>
);

interface ProviderIdDetailsProps {
  providerName: string;
  aliases: SavedProviderAlias[];
  /** Core described only some of the IDs (a record budget left the rest out). */
  incomplete?: boolean;
  /** Opens the existing Change match flow. */
  onReviewMatch: () => void;
  /**
   * One line per current record: its name links to the provider, with a copy-ID
   * icon beside it. Merged and older IDs stay listed under it.
   */
  compact?: boolean;
  /** The editor library's client policy for images; the app's policy when absent. */
  imagesAllowed?: boolean;
}

/**
 * Says what each saved provider ID is: the current record with its name, a
 * provider link and a copyable ID, then the merged and older IDs under it.
 */
const ProviderIdDetails: React.FC<ProviderIdDetailsProps> = ({
  providerName,
  aliases,
  incomplete = false,
  onReviewMatch,
  compact = false,
  imagesAllowed,
}) => {
  const [copyState, setCopyState] = useState<CopyState>(null);
  const appPolicy = useClientPolicy();
  const showImages = imagesAllowed ?? appPolicy.imagesAllowed;
  const [viewing, setViewing] = useState<{ src: string; alt: string } | null>(null);
  const thumbnail = (alias: SavedProviderAlias, small = false) => (
    <ProviderRecordThumbnail
      alias={alias}
      providerName={providerName}
      imagesAllowed={showImages}
      small={small}
      onView={(item, alt) => item.imageUrl && setViewing({ src: item.imageUrl, alt })}
    />
  );
  const ordered = aliases
    .map((alias, index) => ({ alias, index }))
    .sort(
      (left, right) =>
        (statusOrder[left.alias.status ?? 'unknown'] ?? 3) -
          (statusOrder[right.alias.status ?? 'unknown'] ?? 3) || left.index - right.index
    )
    .map(({ alias }) => alias);
  // The provider's retired IDs (merged into another of its records) are one quiet line, not
  // rows of their own: they are kept for old references, not other identities.
  const retired = ordered.filter(isRetiredProviderAlias);
  const shown = ordered.filter((alias) => !isRetiredProviderAlias(alias));
  const current = shown.filter((alias) => alias.status === 'current');
  const copy = async (externalId: string) => {
    try {
      await copyText(externalId);
      setCopyState({ externalId, failed: false });
    } catch {
      setCopyState({ externalId, failed: true });
    }
  };

  // An ID that is not the current record, on one compact line.
  const otherRow = (alias: SavedProviderAlias) => (
    <li
      key={alias.externalId}
      className="flex min-w-0 flex-wrap items-center gap-x-2 text-xs text-pearl-500"
    >
      {thumbnail(alias, true)}
      {/* Thumbnail, line and copy icon stay on one line at any width; the text wraps
              within itself. */}
      <span
        className="min-w-0 flex-1 basis-0 break-words"
        title={[alias.externalId, alias.mergedIntoExternalId].filter(Boolean).join(' → ')}
      >
        <bdi dir="ltr">{otherIdLine(alias, providerName)}</bdi>
      </span>
      <button
        type="button"
        onClick={() => void copy(alias.externalId)}
        title={alias.externalId}
        className="inline-flex min-h-[44px] min-w-[44px] shrink-0 items-center justify-center rounded-md text-pearl-500 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
      >
        <ClipboardDocumentIcon className="h-4 w-4" aria-hidden="true" />
        <span className="sr-only">
          {t`Copy ID`}, {providerName} <bdi dir="ltr">{alias.externalId}</bdi>
        </span>
      </button>
      {copyState?.externalId === alias.externalId &&
        (copyState.failed ? (
          <span role="alert" className="basis-full break-all text-xs text-amber-300">
            {t`Could not copy. The full ID is ${alias.externalId}`}
          </span>
        ) : (
          <span role="status" className="basis-full text-xs text-emerald-300">
            {t`Copied`}
          </span>
        ))}
    </li>
  );

  return (
    <div className={compact ? 'min-w-0 space-y-1' : 'mt-1 space-y-2'}>
      {current.length > 1 && (
        <div className="rounded-md border border-amber-700/50 bg-amber-950/20 px-3 py-2 text-sm text-amber-200">
          <p className="flex items-start gap-2">
            <ExclamationTriangleIcon className="mt-0.5 h-4 w-4 shrink-0" aria-hidden="true" />
            <span>
              {t`These are ${current.length} different identities on ${providerName}. Check which one is right.`}
            </span>
          </p>
          <button
            type="button"
            onClick={onReviewMatch}
            className="mt-1 min-h-[44px] rounded-md px-1 text-sm text-amber-100 underline underline-offset-2 hover:text-amber-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            {t`Review match`}
            <span className="sr-only">, {providerName}</span>
          </button>
        </div>
      )}
      <ul aria-label={t`${providerName} IDs`} className={compact ? 'min-w-0' : 'space-y-2'}>
        {shown.map((alias) => {
          const page = providerPage(alias.url);
          const label = recordLabel(alias);
          if (alias.status === 'current' && compact) {
            const copied = copyState?.externalId === alias.externalId ? copyState : null;
            return (
              <li key={alias.externalId} className="flex min-w-0 flex-wrap items-center gap-x-2">
                {thumbnail(alias)}
                <span className="sr-only">{t`Current record`}: </span>
                <span className="flex min-w-0 flex-1 basis-0 items-center gap-x-1">
                  {page ? (
                    <a
                      href={page}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="inline-flex min-h-[44px] min-w-0 max-w-full items-center gap-1 text-sm text-pearl-100 underline-offset-2 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                    >
                      <span className="min-w-0 truncate">{label || t`Unnamed record`}</span>
                      <span className="sr-only">{t`, View on ${providerName}, opens in a new tab`}</span>
                      <ArrowTopRightOnSquareIcon
                        className="h-3.5 w-3.5 shrink-0 text-pearl-400"
                        aria-hidden="true"
                      />
                    </a>
                  ) : (
                    <span className="min-w-0 truncate text-sm text-pearl-100">
                      {label || t`Unnamed record`}
                    </span>
                  )}
                  <button
                    type="button"
                    title={alias.externalId}
                    onClick={() => void copy(alias.externalId)}
                    className="inline-flex min-h-[44px] min-w-[44px] shrink-0 items-center justify-center rounded-md text-pearl-400 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                  >
                    <ClipboardDocumentIcon className="h-4 w-4" aria-hidden="true" />
                    <span className="sr-only">
                      {t`Copy ID`}, {providerName} <bdi dir="ltr">{alias.externalId}</bdi>
                    </span>
                  </button>
                </span>
                {copied &&
                  (copied.failed ? (
                    <span role="alert" className="basis-full break-all text-xs text-amber-300">
                      {t`Could not copy. The full ID is ${alias.externalId}`}
                    </span>
                  ) : (
                    <span role="status" className="basis-full text-xs text-emerald-300">
                      {t`Copied`}
                    </span>
                  ))}
              </li>
            );
          }
          if (alias.status === 'current') {
            return (
              <li key={alias.externalId} className="flex min-w-0 items-start gap-3">
                {thumbnail(alias)}
                <div className="min-w-0">
                  <p className="break-words text-sm text-pearl-100">
                    <span className="font-medium">{label || t`Unnamed record`}</span>
                    <span className="ms-2 text-xs text-emerald-300">{t`Current record`}</span>
                  </p>
                  <div className="flex flex-wrap items-center gap-x-3">
                    <ProviderIdCopy
                      providerName={providerName}
                      externalId={alias.externalId}
                      copyState={copyState}
                      onCopy={() => void copy(alias.externalId)}
                    />
                    {page && (
                      <a
                        href={page}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="inline-flex min-h-[44px] items-center gap-1 text-xs text-pearl-300 underline underline-offset-2 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                      >
                        {t`View on ${providerName}`}
                        <span className="sr-only">
                          {t`, ${label || shortProviderId(alias.externalId)}, opens in a new tab`}
                        </span>
                        <ArrowTopRightOnSquareIcon className="h-3.5 w-3.5" aria-hidden="true" />
                      </a>
                    )}
                  </div>
                </div>
              </li>
            );
          }
          return otherRow(alias);
        })}
      </ul>
      {retired.length > 0 && (
        <details className="text-xs text-pearl-500">
          <summary className="min-h-[44px] cursor-pointer py-3 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400">
            {plural(retired.length, {
              one: `Also: # retired ${providerName} ID, merged on ${providerName}`,
              other: `Also: # retired ${providerName} IDs, merged on ${providerName}`,
            })}
          </summary>
          <ul aria-label={t`Retired ${providerName} IDs`} className="space-y-1">
            {retired.map(otherRow)}
          </ul>
        </details>
      )}
      {incomplete && (
        <p className="text-xs text-pearl-400">{t`Some older IDs could not be described.`}</p>
      )}
      <ModalDialogShell
        isOpen={viewing !== null}
        title={viewing?.alt ?? ''}
        closeLabel={t`Close image`}
        closeOnBackdropClick
        maxWidthClass="max-w-lg"
        onClose={() => setViewing(null)}
      >
        {viewing && (
          <div className="flex justify-center p-4">
            <PolicyImage
              src={viewing.src}
              allowed={showImages}
              alt={viewing.alt}
              className="max-h-[70vh] w-auto max-w-full rounded object-contain"
            />
          </div>
        )}
      </ModalDialogShell>
    </div>
  );
};

export default ProviderIdDetails;
