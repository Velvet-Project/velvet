import React, { useEffect, useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { DocumentCheckIcon } from '@heroicons/react/24/outline';

import AdminErrorNotice from './AdminErrorNotice';
import LibrarySelect from './LibrarySelect';

import type { AssistedPreview, AssistedTargetKind } from '../../../platform/admin/assistedApi';
import type { OperationalJob } from '../../../platform/admin/jobsApi';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  applyAssistedPreviewMutation,
  createAssistedPreviewMutation,
} from '../../../platform/admin/assistedQueries';
import { operationalJobQuery } from '../../../platform/admin/jobsQueries';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

type PreviewMode = 'filename' | 'auto_tag';

const TARGET_LABELS: Record<AssistedTargetKind, string> = {
  performer: 'Performers',
  studio: 'Studios',
  tag: 'Tags',
};

const TERMINAL_STATUSES = new Set(['succeeded', 'failed', 'cancelled']);

const parseIds = (value: string): string[] =>
  Array.from(
    new Set(
      value
        .split(/[\s,]+/)
        .map((item) => item.trim())
        .filter(Boolean)
    )
  );

const proposalLabel = (proposal: AssistedPreview['proposals'][number]): string => {
  if (proposal.kind === 'field') {
    const value =
      typeof proposal.value === 'string' ? proposal.value : JSON.stringify(proposal.value);
    return `${proposal.field.replaceAll('_', ' ')} → ${value}`;
  }
  return `${proposal.targetKind} → ${proposal.targetName}`;
};

const AssistedCurationAdmin: React.FC = () => {
  const [libraryId, setLibraryId] = useState('');
  const [mode, setMode] = useState<PreviewMode>('filename');
  const [sceneIdsText, setSceneIdsText] = useState('');
  const [sourceIdsText, setSourceIdsText] = useState('');
  const [excludedIdsText, setExcludedIdsText] = useState('');
  const [targetKinds, setTargetKinds] = useState<AssistedTargetKind[]>([
    'performer',
    'studio',
    'tag',
  ]);
  const [includeAncestors, setIncludeAncestors] = useState(true);
  const [preview, setPreview] = useState<AssistedPreview | null>(null);
  const [reviewAcknowledged, setReviewAcknowledged] = useState(false);
  const [job, setJob] = useState<OperationalJob | null>(null);

  const libraries = useQuery(librariesQueryOptions());
  useEffect(() => {
    if (!libraryId && libraries.data?.[0]) setLibraryId(libraries.data[0].id);
  }, [libraries.data, libraryId]);

  const sceneIds = useMemo(() => parseIds(sceneIdsText), [sceneIdsText]);
  const sourceIds = useMemo(() => parseIds(sourceIdsText), [sourceIdsText]);
  const excludedEntityIds = useMemo(() => parseIds(excludedIdsText), [excludedIdsText]);

  const previewMutation = useAdminMutation(createAssistedPreviewMutation, {
    onSuccess: (nextPreview) => {
      setPreview(nextPreview);
      setReviewAcknowledged(false);
      setJob(null);
    },
  });

  const applyMutation = useAdminMutation(applyAssistedPreviewMutation, { onSuccess: setJob });

  const trackedJob = useQuery({
    ...operationalJobQuery(libraryId, job?.id ?? ''),
    enabled: Boolean(libraryId && job?.id && !TERMINAL_STATUSES.has(job.status)),
    refetchInterval: (query) =>
      query.state.data && TERMINAL_STATUSES.has(query.state.data.status) ? false : 1000,
  });
  useEffect(() => {
    if (trackedJob.data) setJob(trackedJob.data);
  }, [trackedJob.data]);

  const toggleTarget = (kind: AssistedTargetKind) => {
    setTargetKinds((current) =>
      current.includes(kind) ? current.filter((item) => item !== kind) : [...current, kind]
    );
  };

  const resetPreview = () => {
    setPreview(null);
    setReviewAcknowledged(false);
    setJob(null);
    previewMutation.reset();
    applyMutation.reset();
  };

  const canPreview =
    Boolean(libraryId) &&
    sceneIds.length <= 500 &&
    sourceIds.length <= 100 &&
    excludedEntityIds.length <= 500 &&
    (mode === 'filename' ? sceneIds.length > 0 : sceneIds.length > 0 || sourceIds.length > 0) &&
    (mode === 'filename' || targetKinds.length > 0);
  const error = libraries.error || previewMutation.error || applyMutation.error || trackedJob.error;

  return (
    <section id="assisted-curation" className="mt-10 border-t border-noir-700 pt-8">
      <div className="flex items-start gap-3">
        <DocumentCheckIcon className="mt-0.5 h-5 w-5 shrink-0 text-crimson-400" />
        <div>
          <h2 className="text-lg font-semibold text-pearl-50">Assisted curation</h2>
          <p className="mt-1 max-w-3xl text-sm leading-6 text-pearl-500">
            Preview filename-derived claims or path-based Auto Tag matches before creating a durable
            metadata job. Existing overrides and keep-separate decisions stay authoritative.
          </p>
        </div>
      </div>

      <div className="mt-5 grid gap-4 rounded-lg border border-noir-700 bg-noir-900 p-4 lg:grid-cols-2">
        <LibrarySelect
          libraries={libraries.data}
          value={libraryId}
          onChange={(id) => {
            setLibraryId(id);
            resetPreview();
          }}
        />
        <label className="text-xs font-medium text-pearl-400">
          Workflow
          <select
            value={mode}
            onChange={(event) => {
              setMode(event.target.value as PreviewMode);
              resetPreview();
            }}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
          >
            <option value="filename">Filename parser</option>
            <option value="auto_tag">Auto Tag</option>
          </select>
        </label>
        <label className="text-xs font-medium text-pearl-400 lg:col-span-2">
          Scene IDs
          <textarea
            value={sceneIdsText}
            onChange={(event) => {
              setSceneIdsText(event.target.value);
              resetPreview();
            }}
            rows={3}
            placeholder="Paste up to 500 scene IDs, separated by commas or new lines"
            className="mt-1 w-full rounded-md border border-noir-600 bg-noir-850 px-3 py-2 text-sm text-pearl-100 placeholder:text-pearl-500"
          />
          <span className="mt-1 block text-xs font-normal text-pearl-500">
            {sceneIds.length} of 500 scenes selected
          </span>
        </label>

        {mode === 'auto_tag' && (
          <>
            <label className="text-xs font-medium text-pearl-400">
              Source IDs (optional)
              <textarea
                value={sourceIdsText}
                onChange={(event) => {
                  setSourceIdsText(event.target.value);
                  resetPreview();
                }}
                rows={2}
                className="mt-1 w-full rounded-md border border-noir-600 bg-noir-850 px-3 py-2 text-sm text-pearl-100"
              />
              <span className="mt-1 block text-xs font-normal text-pearl-500">
                {sourceIds.length} of 100 sources selected
              </span>
            </label>
            <label className="text-xs font-medium text-pearl-400">
              Excluded entity IDs (optional)
              <textarea
                value={excludedIdsText}
                onChange={(event) => {
                  setExcludedIdsText(event.target.value);
                  resetPreview();
                }}
                rows={2}
                className="mt-1 w-full rounded-md border border-noir-600 bg-noir-850 px-3 py-2 text-sm text-pearl-100"
              />
              <span className="mt-1 block text-xs font-normal text-pearl-500">
                {excludedEntityIds.length} of 500 entities excluded
              </span>
            </label>
            <fieldset className="lg:col-span-2">
              <legend className="text-xs font-medium text-pearl-400">Match targets</legend>
              <div className="mt-2 flex flex-wrap gap-x-6 gap-y-3">
                {(Object.keys(TARGET_LABELS) as AssistedTargetKind[]).map((kind) => (
                  <label
                    key={kind}
                    className="flex min-h-[44px] items-center gap-2 text-sm text-pearl-200"
                  >
                    <input
                      type="checkbox"
                      checked={targetKinds.includes(kind)}
                      onChange={() => {
                        toggleTarget(kind);
                        resetPreview();
                      }}
                      className="h-4 w-4 rounded border-noir-500 bg-noir-850 text-crimson-500"
                    />
                    {TARGET_LABELS[kind]}
                  </label>
                ))}
                <label className="flex min-h-[44px] items-center gap-2 text-sm text-pearl-200">
                  <input
                    type="checkbox"
                    checked={includeAncestors}
                    onChange={(event) => {
                      setIncludeAncestors(event.target.checked);
                      resetPreview();
                    }}
                    className="h-4 w-4 rounded border-noir-500 bg-noir-850 text-crimson-500"
                  />
                  Include tag ancestors
                </label>
              </div>
            </fieldset>
          </>
        )}

        <div className="lg:col-span-2">
          <button
            type="button"
            onClick={() =>
              previewMutation.mutate(
                mode === 'filename'
                  ? { mode, libraryId, sceneIds }
                  : {
                      mode,
                      libraryId,
                      input: {
                        sceneIds,
                        sourceIds,
                        targetKinds,
                        excludedEntityIds,
                        includeAncestors,
                      },
                    }
              )
            }
            disabled={!canPreview || previewMutation.isPending}
            className="inline-flex min-h-[44px] items-center justify-center rounded-md bg-crimson-700 px-4 text-sm font-medium text-white hover:bg-crimson-600 disabled:opacity-50"
          >
            {previewMutation.isPending
              ? 'Building preview…'
              : mode === 'filename'
                ? 'Preview filename claims'
                : 'Preview Auto Tag matches'}
          </button>
        </div>
      </div>

      {error && (
        <div className="mt-4">
          <AdminErrorNotice
            summary="Assisted curation could not be loaded. Try again."
            detail={error.message}
          />
        </div>
      )}

      {preview && (
        <div className="mt-6 rounded-lg border border-noir-700 bg-noir-900 p-4">
          <div className="flex flex-col gap-2 border-b border-noir-700 pb-4 sm:flex-row sm:items-start sm:justify-between">
            <div>
              <h3 className="text-sm font-semibold text-pearl-100">Review proposed changes</h3>
              <p className="mt-1 text-xs text-pearl-500">
                {preview.parser} · version {preview.parserVersion}
              </p>
            </div>
            <p className="text-xs text-pearl-500">Evidence {preview.evidenceDigest.slice(0, 12)}</p>
          </div>

          <dl className="mt-4 grid grid-cols-2 gap-3 text-sm sm:grid-cols-5">
            {[
              ['Scenes', preview.counts.scenes],
              ['Proposals', preview.counts.proposals],
              ['Conflicts', preview.counts.conflicts],
              ['Fields', preview.counts.fields],
              ['Relationships', preview.counts.relations],
            ].map(([label, value]) => (
              <div key={label}>
                <dt className="text-xs text-pearl-500">{label}</dt>
                <dd className="mt-1 font-medium tabular-nums text-pearl-100">{value}</dd>
              </div>
            ))}
          </dl>

          <div className="mt-4 grid gap-2 border-y border-noir-700 py-4 text-sm sm:grid-cols-3">
            <p className="text-pearl-200">
              {preview.consequences.metadataChanges} metadata{' '}
              {preview.consequences.metadataChanges === 1 ? 'change' : 'changes'}
            </p>
            <p className="text-pearl-200">
              {preview.consequences.physicalChanges} files changed or deleted
            </p>
            <p className="text-pearl-200">
              {preview.consequences.outboundSubmissions} outbound submissions
            </p>
          </div>

          <ul className="mt-4 max-h-[28rem] divide-y divide-noir-700 overflow-y-auto border-y border-noir-700">
            {preview.proposals.map((proposal) => (
              <li key={proposal.id} className="py-3">
                <div className="flex flex-col gap-1 sm:flex-row sm:items-start sm:justify-between">
                  <div>
                    <p className="text-sm text-pearl-100">{proposalLabel(proposal)}</p>
                    <p className="mt-1 text-xs text-pearl-500">Scene {proposal.sceneId}</p>
                  </div>
                  <span
                    className={
                      proposal.conflict ? 'text-xs text-amber-300' : 'text-xs text-emerald-300'
                    }
                  >
                    {proposal.conflict
                      ? 'Conflict — skipped'
                      : `${Math.round(proposal.confidence * 100)}% confidence`}
                  </span>
                </div>
                {proposal.conflictReason && (
                  <p className="mt-2 text-xs text-amber-200">{proposal.conflictReason}</p>
                )}
                <p className="mt-2 break-all text-xs text-pearl-500">
                  {proposal.evidence.filename}
                </p>
                <p className="mt-1 text-xs text-pearl-500">
                  {proposal.evidence.origin} · version {proposal.evidence.version} · matched “
                  {proposal.evidence.matchedValue}”
                </p>
              </li>
            ))}
          </ul>

          <label className="mt-5 flex min-h-[44px] items-start gap-3 text-sm leading-6 text-pearl-200">
            <input
              type="checkbox"
              checked={reviewAcknowledged}
              onChange={(event) => setReviewAcknowledged(event.target.checked)}
              className="mt-1 h-4 w-4 rounded border-noir-500 bg-noir-850 text-crimson-500"
            />
            I reviewed the evidence and conflicts. Apply only the non-conflicting metadata changes.
          </label>
          <button
            type="button"
            onClick={() => preview && applyMutation.mutate({ libraryId, preview })}
            disabled={!reviewAcknowledged || applyMutation.isPending || Boolean(job)}
            className="mt-3 inline-flex min-h-[44px] items-center justify-center rounded-md border border-crimson-700 px-4 text-sm font-medium text-crimson-200 hover:bg-crimson-950/40 disabled:opacity-50"
          >
            {applyMutation.isPending ? 'Queuing changes…' : 'Apply reviewed changes'}
          </button>
          {job && (
            <p role="status" className="mt-3 text-sm text-pearl-300">
              {job.status === 'queued'
                ? 'Queued'
                : job.status.charAt(0).toUpperCase() + job.status.slice(1)}{' '}
              operation {job.id}. Progress is also available in Operations.
            </p>
          )}
        </div>
      )}
    </section>
  );
};

export default AssistedCurationAdmin;
