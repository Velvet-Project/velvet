import { t } from '@lingui/core/macro';
import type { OperationalJob } from './jobsApi';
import type { MetadataProviderDiagnostic, MetadataProviderOutcome } from '../velvet/generated';

export class MetadataImportError extends Error {}

/** Job results are free-form JSON in the contract (`result: unknown`), so they are checked here. */
const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null;

/** The provider and entity a metadata job recorded in its free-form result, when present. */
export const metadataJobSubject = (
  job: Pick<OperationalJob, 'result'>
): { providerId: string | null; entityId: string | null } => {
  const result = isRecord(job.result) ? job.result : {};
  return {
    providerId: typeof result.providerId === 'string' ? result.providerId : null,
    entityId: typeof result.entityId === 'string' ? result.entityId : null,
  };
};

export interface MetadataJobOutcome {
  code: MetadataProviderOutcome['outcome'] | 'unknown';
  state: 'applied' | 'partial' | 'not_applied' | 'unknown';
  label: string;
  description: string;
}

/** A finished worker does not establish that provider metadata was imported. */
export const metadataJobOutcome = (job: OperationalJob): MetadataJobOutcome => {
  const outcome =
    isRecord(job.result) &&
    (job.result.galleryImportFailed === undefined ||
      typeof job.result.galleryImportFailed === 'boolean')
      ? job.result.outcome
      : undefined;
  switch (outcome) {
    case 'matched':
      if (
        isRecord(job.result) &&
        job.result.claimCount === 0 &&
        job.result.importedImageCount === 0 &&
        !job.result.galleryImportFailed &&
        !job.result.imagePullQueued &&
        !job.result.diagnostic
      ) {
        return {
          code: outcome,
          state: 'not_applied',
          label: t`No images yet`,
          description: t`No images yet`,
        };
      }
      if (isRecord(job.result) && job.result.galleryImportFailed === true) {
        const diagnostic = metadataDiagnostic(job);
        const description =
          diagnostic?.code === 'gallery_persist_failed'
            ? t`The match and metadata were saved, but images could not be saved to the library. Use Refresh metadata to retry.`
            : diagnostic?.code === 'image_host_rejected'
              ? t`The match and metadata were saved, but the provider image host is not allowed. Review the provider's permitted image hosts in Administration.`
              : diagnostic?.code === 'image_download_failed'
                ? t`The match and metadata were saved, but provider images could not be downloaded. Use Refresh metadata to retry later.`
                : t`The match and metadata were saved, but provider images could not be added. Review Activity for the cause before retrying.`;
        return {
          code: outcome,
          state: 'partial',
          label: t`Metadata saved; images need attention`,
          description,
        };
      }
      return {
        code: outcome,
        state: 'applied',
        label: t`Metadata imported`,
        description: t`Provider metadata was imported. Protected values retain their current resolution.`,
      };
    case 'claims_rejected':
      return {
        code: outcome,
        state: 'not_applied',
        label: t`Provider data rejected`,
        description: t`Provider data rejected. Metadata was not imported. Review the provider match and metadata before retrying.`,
      };
    case 'no_match':
      return {
        code: outcome,
        state: 'not_applied',
        label: t`No match found`,
        description: t`No match found. Try another search or provider; existing metadata is unchanged.`,
      };
    case 'review_required':
      return {
        code: outcome,
        state: 'not_applied',
        label: t`Review required`,
        description: t`Review required. Choose a provider candidate before importing metadata.`,
      };
    case 'match_rejected':
      return {
        code: outcome,
        state: 'not_applied',
        label: t`Match rejected`,
        description: t`Match rejected. A previous review marked this candidate as incorrect or separate. Review that decision before importing.`,
      };
    default:
      return {
        code: 'unknown',
        state: 'unknown',
        label: t`Import result unavailable`,
        description: t`Import result unavailable. This job did not record a recognized metadata outcome. Check the entity and Activity before retrying.`,
      };
  }
};

export const metadataImportProblem = (job: OperationalJob): string | null => {
  const outcome = metadataJobOutcome(job);
  return outcome.state === 'applied' ? null : outcome.description;
};

export const metadataDiagnostic = (
  job: OperationalJob
): { code: MetadataProviderDiagnostic['code']; message: string } | null => {
  const diagnostic = isRecord(job.result) ? job.result.diagnostic : null;
  if (!isRecord(diagnostic) || typeof diagnostic.code !== 'string') return null;
  const messages: Record<MetadataProviderDiagnostic['code'], string> = {
    no_match: t`The provider did not return a match.`,
    match_review_required: t`A provider candidate needs review.`,
    claim_rejected: t`The metadata import could not be committed.`,
    match_rejected_by_operator: t`An existing review decision prevents this import.`,
    gallery_persist_failed: t`Downloaded provider images could not be saved to the catalog.`,
    artwork_request_failed: t`Provider images were imported, but artwork generation could not be queued.`,
    artwork_bind_failed: t`Generated provider artwork could not be selected for this entity.`,
    image_host_rejected: t`The image host is not permitted by the provider policy.`,
    image_integrity_failed: t`The provider image did not pass integrity checks.`,
    image_download_failed: t`A provider image could not be downloaded.`,
    image_import_failed: t`Provider images could not be imported. Review the configured image storage and provider settings.`,
  };
  if (!Object.hasOwn(messages, diagnostic.code)) return null;
  const code = diagnostic.code as MetadataProviderDiagnostic['code'];
  return { code, message: messages[code] };
};
