import React, { useEffect, useId, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query';

import {
  getCanonicalScene,
  rescanCanonicalScene,
  type CanonicalScene,
} from '../platform/velvet/canonicalScenesSdk';
import SceneAdvancedGeneration from './SceneAdvancedGeneration';
import {
  generateCatalogArtwork,
  getCatalogArtwork,
  getGeneratedAsset,
  regenerateGeneratedAsset,
  startSeekAssetGeneration,
  type ArtworkTarget,
  type GeneratedAssetJob,
  type SeekAssetGenerationRequest,
} from '../platform/velvet/generatedAssetsSdk';
import { queryKeys } from '../platform/query/keys';
import { refreshSceneArtwork, sceneCoverTarget } from '../platform/velvet/catalogArtworkQueries';
import { processingMonitorQuery } from '../platform/admin/processingControl';

const isProcessing = (status?: string): boolean => status === 'pending' || status === 'running';
const makeIdempotencyKey = (): string =>
  globalThis.crypto?.randomUUID?.() ?? `web-${Date.now()}-${Math.random()}`;
const playbackTimeLabel = (timestampMs: number): string => {
  const seconds = Math.max(0, Math.floor(timestampMs / 1000));
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;
};

// Omit over each member of a union, so a seek request keeps its type discriminant.
type DistributiveOmit<T, K extends PropertyKey> = T extends unknown ? Omit<T, K> : never;
type SeekBody = DistributiveOmit<SeekAssetGenerationRequest, 'idempotencyKey'>;

type OutputId = 'thumbnail' | 'automaticFrame' | 'preview' | 'scrubber' | 'fingerprint';
type OutputState = 'missing' | 'queued' | 'running' | 'ready' | 'failed' | 'stale';

const outputState = (status?: string): OutputState => {
  switch (status) {
    case 'pending':
      return 'queued';
    case 'running':
    case 'ready':
    case 'failed':
    case 'stale':
      return status;
    default:
      return 'missing';
  }
};

const stateLabel = (state: OutputState): string => {
  switch (state) {
    case 'queued':
      return t`Queued`;
    case 'running':
      return t`Running`;
    case 'ready':
      return t`Ready`;
    case 'failed':
      return t`Failed`;
    case 'stale':
      return t`Out of date`;
    default:
      return t`Missing`;
  }
};

// The one action a row offers follows its state.
type RowAction = 'generate' | 'regenerate' | 'promote';
const rowAction = (state: OutputState): RowAction =>
  state === 'queued'
    ? 'promote'
    : state === 'missing' || state === 'failed'
      ? 'generate'
      : 'regenerate';
const needsGeneration = (state: OutputState): boolean =>
  state === 'missing' || state === 'failed' || state === 'stale';

interface RowResult {
  tone: 'status' | 'alert';
  text: string;
}

// What the server did with one request: created is a job this request queued
// or moved to the front; otherwise the returned asset says what was already there.
const describeResponse = (response: GeneratedAssetJob, promotion: boolean): RowResult => {
  if (response.created !== false) {
    return { tone: 'status', text: promotion ? t`Moved to the front.` : t`Queued.` };
  }
  switch (response.asset?.status) {
    case 'ready':
      return { tone: 'status', text: t`Already ready.` };
    case 'running':
      return { tone: 'status', text: t`Already running.` };
    default:
      return { tone: 'status', text: t`Already queued.` };
  }
};

interface TrackedAsset {
  id?: string;
  state: OutputState;
  failure?: string;
  // The asset exists but its status is still loading or could not be read.
  statusUnknown: boolean;
  statusError: boolean;
  retryStatus: () => void;
  // Follows a newly queued asset until the scene catalog reports it.
  track: (assetId: string) => void;
}

// useTrackedAsset is one output's asset and its status. The badge and every action read the
// same status: the asset's own, polled while it is processing, rather than the scene summary,
// which can lag it by a poll.
function useTrackedAsset(
  client: QueryClient,
  scene: CanonicalScene,
  summaryId: string | undefined,
  summaryStatus: string | undefined
): TrackedAsset {
  const [requested, setRequested] = useState<{ id: string; previousId?: string }>();
  // Keep a newly queued ID until the catalog catches up, but never pin a superseded selection.
  const authoritativeId = summaryId || undefined;
  useEffect(() => {
    if (requested && authoritativeId !== requested.previousId) setRequested(undefined);
  }, [authoritativeId, requested]);
  const pinned = Boolean(requested && authoritativeId === requested.previousId);
  const currentId = pinned ? requested!.id : authoritativeId;
  const asset = useQuery({
    queryKey: queryKeys.generatedAsset(scene.library.id, currentId ?? ''),
    queryFn: ({ signal }) => getGeneratedAsset(scene.library.id, currentId!, signal),
    enabled: Boolean(currentId),
    retry: false,
    refetchInterval: (query) => (isProcessing(query.state.data?.status) ? 2000 : 5000),
  });
  // Without an asset there is nothing to regenerate, whatever the summary says.
  const status = currentId
    ? (asset.data?.status ?? (pinned ? 'pending' : summaryStatus))
    : 'missing';
  const previousStatus = useRef(status);
  useEffect(() => {
    if (isProcessing(previousStatus.current) && !isProcessing(status)) {
      // Refresh both detail and card artwork only after the server finishes the durable job.
      void refreshSceneArtwork(client, scene.library.id, scene.id);
    }
    previousStatus.current = status;
  }, [client, status, scene.id, scene.library.id]);
  const state = outputState(status);
  return {
    id: currentId,
    state,
    failure: state === 'failed' ? asset.data?.error?.message || undefined : undefined,
    statusUnknown: Boolean(currentId && (asset.isPending || asset.isError)),
    statusError: asset.isError,
    retryStatus: () => void asset.refetch(),
    track: (assetId) => setRequested({ id: assetId, previousId: authoritativeId }),
  };
}

interface OutputTarget {
  tracked: TrackedAsset;
  create: (idempotencyKey: string) => Promise<GeneratedAssetJob>;
}

interface OutputSpec extends OutputTarget {
  id: OutputId;
  label: string;
  state: OutputState;
  actionNames: Record<RowAction, string>;
  disabledReason?: string;
  // What Regenerate replaces when it is not the asset whose state the row shows: the
  // scrubber's frames, from which the server makes its timing again.
  replace?: OutputTarget;
}

const statusBadgeClass: Record<OutputState, string> = {
  ready: 'border-noir-600 text-pearl-200',
  queued: 'border-noir-600 text-pearl-300',
  running: 'border-noir-600 text-pearl-100',
  failed: 'border-crimson-700 text-crimson-300',
  stale: 'border-noir-600 text-pearl-400',
  missing: 'border-noir-700 text-pearl-500',
};

const actionLabel = (action: RowAction): string =>
  action === 'promote' ? t`Move to front` : action === 'generate' ? t`Generate` : t`Regenerate`;

// The recipe of the scene's automatic frame cover, the frame the server's cover picker
// chooses.
const AUTOMATIC_FRAME_COVER_RECIPE = 'scene-cover-v1';

function StatusBadge({ spec }: { spec: OutputSpec }): React.ReactElement {
  const { tracked, state } = spec;
  return (
    <span
      title={tracked.failure}
      className={`rounded border px-2 py-0.5 text-xs font-medium ${
        tracked.statusError ? statusBadgeClass.missing : statusBadgeClass[state]
      }`}
    >
      {tracked.statusError ? t`Status unavailable` : stateLabel(state)}
    </span>
  );
}

// OutputNotes is what an output's status says below its name: its failure, why its action is
// unavailable, and what each request did.
function OutputNotes({
  spec,
  results,
  showDisabledReason = true,
}: {
  spec: OutputSpec;
  results: RowResult[];
  showDisabledReason?: boolean;
}): React.ReactElement {
  const { tracked } = spec;
  return (
    <>
      {tracked.failure && <p className="mt-1 text-xs text-crimson-300">{tracked.failure}</p>}
      {showDisabledReason && spec.disabledReason && (
        <p className="mt-1 text-xs text-pearl-500">{spec.disabledReason}</p>
      )}
      <p role="status" className="mt-1 text-xs text-pearl-400 empty:hidden">
        {results
          .filter((item) => item.tone === 'status')
          .map((item) => item.text)
          .join(' ')}
      </p>
      {results
        .filter((item) => item.tone === 'alert')
        .map((item) => (
          <p key={item.text} role="alert" className="mt-1 text-xs text-crimson-300">
            {item.text}
          </p>
        ))}
      {tracked.statusError && (
        <button
          type="button"
          className="mt-1 min-h-[44px] text-xs text-pearl-300 underline underline-offset-2 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          onClick={tracked.retryStatus}
        >{t`Retry status check`}</button>
      )}
    </>
  );
}

// The one action an output offers, named by its state.
function OutputAction({
  spec,
  busy,
  onAction,
}: {
  spec: OutputSpec;
  busy: boolean;
  onAction: () => void;
}): React.ReactElement {
  const { tracked, state } = spec;
  const action = rowAction(state);
  const disabled =
    busy || state === 'running' || tracked.statusUnknown || Boolean(spec.disabledReason);
  return (
    <button
      type="button"
      disabled={disabled}
      aria-label={spec.actionNames[action]}
      onClick={onAction}
      className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
    >
      {actionLabel(action)}
    </button>
  );
}

// OutputOption is one extra output inside a row, such as the thumbnail row's automatic frame
// cover: its own name, badge, result and action, below the row's own. The row
// already says why its outputs are unavailable, so the option does not repeat it.
function OutputOption({
  spec,
  busy,
  result,
  onAction,
}: {
  spec: OutputSpec;
  busy: boolean;
  result?: RowResult;
  onAction: () => void;
}): React.ReactElement {
  const nameId = useId();
  return (
    <div
      role="group"
      aria-labelledby={nameId}
      className="flex basis-full flex-wrap items-center gap-x-4 gap-y-2 border-t border-noir-800 pt-2"
    >
      <div className="min-w-0 flex-1 basis-48">
        <div className="flex flex-wrap items-center gap-2">
          <span id={nameId} className="text-sm text-pearl-300">
            {spec.label}
          </span>
          <StatusBadge spec={spec} />
        </div>
        <OutputNotes spec={spec} results={result ? [result] : []} showDisabledReason={false} />
      </div>
      <OutputAction spec={spec} busy={busy} onAction={onAction} />
    </div>
  );
}

// AutomaticFrameCoverOption offers the scene's automatic frame cover in the thumbnail row
// when the cover is another one, such as a metadata agent's or a current frame.
// The server makes it at once, as the person's choice, even over an agent's cover, and binds
// it when it is ready; the option then goes. It follows its own request's asset, so it starts
// again as Missing whenever it is offered again.
function AutomaticFrameCoverOption({
  client,
  scene,
  target,
  disabledReason,
  busy,
  result,
  onRun,
}: {
  client: QueryClient;
  scene: CanonicalScene;
  target: ArtworkTarget;
  disabledReason?: string;
  busy: boolean;
  result?: RowResult;
  onRun: (spec: OutputSpec) => void;
}): React.ReactElement {
  const tracked = useTrackedAsset(client, scene, undefined, undefined);
  const spec: OutputSpec = {
    id: 'automaticFrame',
    label: t`Automatic frame cover`,
    state: tracked.state,
    tracked,
    create: (key) => generateCatalogArtwork(target, key),
    actionNames: {
      generate: t`Generate automatic frame cover`,
      regenerate: t`Regenerate automatic frame cover`,
      promote: t`Move to front: automatic frame cover`,
    },
    disabledReason,
  };
  return <OutputOption spec={spec} busy={busy} result={result} onAction={() => onRun(spec)} />;
}

function OutputRow({
  spec,
  busy,
  result,
  secondary,
  secondaryResult,
  option,
  onAction,
}: {
  spec: OutputSpec;
  busy: boolean;
  result?: RowResult;
  secondary?: React.ReactNode;
  secondaryResult?: RowResult;
  option?: React.ReactNode;
  onAction: () => void;
}): React.ReactElement {
  const nameId = useId();
  const results = [result, secondaryResult].filter(Boolean) as RowResult[];
  return (
    <li aria-labelledby={nameId} className="flex flex-wrap items-center gap-x-4 gap-y-2 py-3">
      <div className="min-w-0 flex-1 basis-48">
        <div className="flex flex-wrap items-center gap-2">
          <span id={nameId} className="text-sm font-medium text-pearl-200">
            {spec.label}
          </span>
          <StatusBadge spec={spec} />
        </div>
        <OutputNotes spec={spec} results={results} />
      </div>
      <div className="flex flex-wrap items-center gap-2">
        {secondary}
        <OutputAction spec={spec} busy={busy} onAction={onAction} />
      </div>
      {option}
    </li>
  );
}

export default function SceneGenerationPanel({
  scene: initialScene,
  activeRenditionId,
  playbackPosition,
}: {
  scene: CanonicalScene;
  activeRenditionId?: string;
  playbackPosition?: { renditionId: string; timestampMs: number };
}): React.ReactElement {
  const client = useQueryClient();
  const sceneQuery = useQuery({
    queryKey: queryKeys.canonicalScene(initialScene.id),
    queryFn: ({ signal }) => getCanonicalScene(initialScene.id, signal),
    initialData: initialScene,
    // Also discover jobs queued automatically by the server (including scrubber timing).
    refetchInterval: 5000,
  });
  const scene = sceneQuery.data;
  const isFilm = scene.contentType === 'film';
  const heading = isFilm ? t`Generate film media` : t`Generate scene media`;
  const renditions = scene.editions.flatMap((edition) =>
    edition.presentations.flatMap((presentation) => presentation.renditions)
  );
  const available = (rendition: (typeof renditions)[number]) =>
    Boolean(
      rendition.videoCodec &&
      rendition.blob?.id &&
      rendition.availability.some((location) => location.available && location.source.enabled)
    );
  const [renditionId, setRenditionId] = useState(
    () => (renditions.find(available) ?? renditions[0])?.id ?? ''
  );
  const rendition = renditions.find((item) => item.id === renditionId);
  const target = sceneCoverTarget(scene.library.id, scene.id);
  const cover = useQuery({
    queryKey: queryKeys.catalogArtwork(target),
    queryFn: ({ signal }) => getCatalogArtwork(target, signal),
    retry: false,
    refetchInterval: 5000,
  });
  const currentFrame = useMutation({
    mutationFn: () => generateCatalogArtwork(target, makeIdempotencyKey(), playbackPosition),
    onSuccess: () => {
      void cover.refetch();
      void sceneQuery.refetch();
    },
  });
  const rescan = useMutation({
    mutationFn: () => rescanCanonicalScene(scene.library.id, scene.id),
    onSuccess: () => {
      void sceneQuery.refetch();
    },
  });
  const processing = useQuery({ ...processingMonitorQuery(), retry: false });
  const currentFrameAvailable = Boolean(
    playbackPosition &&
    (!activeRenditionId || playbackPosition.renditionId === activeRenditionId) &&
    renditions.some((item) => item.id === playbackPosition.renditionId && available(item))
  );
  const unavailableReason = t`An available video file is required. Check this location before retrying.`;
  const seekDisabled =
    !rendition || !available(rendition)
      ? unavailableReason
      : rendition.durationMs < 1000
        ? t`Media inspection must provide a valid duration first.`
        : undefined;
  const duration = rendition?.durationMs ?? 0;
  const intervalMs = Math.max(10000, Math.ceil(duration / 400));
  const frames = Math.max(1, Math.ceil(duration / intervalMs));
  const columns = Math.min(20, frames);
  const summary = (type: 'preview' | 'sprite' | 'perceptual_fingerprint' | 'vtt') =>
    rendition?.seekAssets.find((item) => item.type === type);

  const coverAsset = useTrackedAsset(
    client,
    scene,
    cover.data?.assetId || undefined,
    cover.data?.status
  );
  const previewAsset = useTrackedAsset(
    client,
    scene,
    summary('preview')?.assetId,
    summary('preview')?.status
  );
  const spriteAsset = useTrackedAsset(
    client,
    scene,
    summary('sprite')?.assetId,
    summary('sprite')?.status
  );
  const timingAsset = useTrackedAsset(
    client,
    scene,
    summary('vtt')?.assetId,
    summary('vtt')?.status
  );
  const fingerprintAsset = useTrackedAsset(
    client,
    scene,
    summary('perceptual_fingerprint')?.assetId,
    summary('perceptual_fingerprint')?.status
  );

  const seek = (body: SeekBody) => (idempotencyKey: string) =>
    startSeekAssetGeneration(scene.library.id, { ...body, idempotencyKey });
  const blobId = rendition?.blob?.id ?? '';
  const spriteTarget: OutputTarget = {
    tracked: spriteAsset,
    create: seek({
      type: 'sprite',
      blobId,
      renditionId,
      width: 160,
      height: 90,
      intervalMs,
      columns,
      rows: Math.ceil(frames / columns),
    }),
  };
  // Scrubber frames and timing are one output: the frames until they are ready, then their
  // timing (seek manifest), which a ready sprite does not make a ready scrubber.
  const scrubberOnTiming = spriteAsset.state === 'ready' && Boolean(spriteAsset.id);
  const specs: OutputSpec[] = [
    {
      id: 'thumbnail',
      label: isFilm ? t`Thumbnail / film cover` : t`Thumbnail / scene cover`,
      state: coverAsset.state,
      tracked: coverAsset,
      create: (key) => generateCatalogArtwork(target, key),
      actionNames: {
        generate: t`Generate thumbnail`,
        regenerate: t`Regenerate thumbnail`,
        promote: t`Move to front: thumbnail`,
      },
      disabledReason: cover.isPending
        ? t`Loading cover status…`
        : cover.isError
          ? t`Cover status could not be loaded.`
          : !renditions.some(available)
            ? unavailableReason
            : undefined,
    },
    {
      id: 'preview',
      label: t`Preview`,
      state: previewAsset.state,
      tracked: previewAsset,
      create: seek({
        type: 'preview',
        blobId,
        renditionId,
        width: 320,
        height: 180,
        startMs: 0,
        durationMs: Math.min(10000, duration),
      }),
      actionNames: {
        generate: t`Generate preview`,
        regenerate: t`Regenerate preview`,
        promote: t`Move to front: preview`,
      },
      disabledReason: seekDisabled,
    },
    {
      id: 'scrubber',
      label: t`Scrubber frames and timing`,
      ...(scrubberOnTiming
        ? {
            state: timingAsset.state,
            tracked: timingAsset,
            create: seek({ type: 'vtt', blobId, renditionId, spriteAssetId: spriteAsset.id! }),
            replace: spriteTarget,
          }
        : { state: spriteAsset.state, ...spriteTarget }),
      actionNames: {
        generate: t`Generate scrubber`,
        regenerate: t`Regenerate scrubber`,
        promote: t`Move to front: scrubber`,
      },
      disabledReason: seekDisabled,
    },
    {
      id: 'fingerprint',
      label: t`Fingerprint`,
      state: fingerprintAsset.state,
      tracked: fingerprintAsset,
      create: seek({
        type: 'perceptual_fingerprint',
        blobId,
        renditionId,
        intervalMs: Math.min(120000, Math.max(10000, Math.ceil(duration / 10000))),
      }),
      actionNames: {
        generate: t`Generate fingerprint`,
        regenerate: t`Regenerate fingerprint`,
        promote: t`Move to front: fingerprint`,
      },
      disabledReason: seekDisabled,
    },
  ];

  const [busy, setBusy] = useState<ReadonlySet<OutputId>>(() => new Set());
  const [results, setResults] = useState<Partial<Record<OutputId, RowResult>>>({});
  const [bulk, setBulk] = useState<'missing' | 'replace' | undefined>();
  const [confirmingReplace, setConfirmingReplace] = useState(false);
  const [requestedWork, setRequestedWork] = useState(false);
  const confirmButton = useRef<HTMLButtonElement>(null);
  const regenerateAllButton = useRef<HTMLButtonElement>(null);
  const confirmWasOpen = useRef(false);
  useEffect(() => {
    // The confirmation takes focus while it is open and gives it back when it closes.
    if (confirmingReplace) confirmButton.current?.focus();
    else if (confirmWasOpen.current) regenerateAllButton.current?.focus();
    confirmWasOpen.current = confirmingReplace;
  }, [confirmingReplace]);
  // The automatic frame cover is offered over any other cover; with none, the row's own
  // action makes it.
  const offerAutomaticFrame =
    Boolean(cover.data?.assetId) && cover.data?.recipeVersion !== AUTOMATIC_FRAME_COVER_RECIPE;
  useEffect(() => {
    if (offerAutomaticFrame) return;
    setResults((current) => {
      if (!current.automaticFrame) return current;
      const next = { ...current };
      delete next.automaticFrame;
      return next;
    });
  }, [offerAutomaticFrame]);
  // Results describe one media version; another version starts clean.
  useEffect(() => {
    setResults({});
    setRequestedWork(false);
  }, [renditionId]);

  // run requests one output. replace regenerates what is there (Regenerate all); otherwise the
  // row's own action runs: Generate, Regenerate, or Move to front, which the server does by
  // promoting the queued job on the interactive lane.
  const run = async (spec: OutputSpec, replace: boolean): Promise<void> => {
    const promotion = !replace && spec.state === 'queued';
    const chosen: OutputTarget =
      (replace || spec.state === 'ready') && spec.replace ? spec.replace : spec;
    setBusy((current) => new Set(current).add(spec.id));
    try {
      const response = chosen.tracked.id
        ? await regenerateGeneratedAsset(scene.library.id, chosen.tracked.id, makeIdempotencyKey())
        : await chosen.create(makeIdempotencyKey());
      client.setQueryData(
        queryKeys.generatedAsset(scene.library.id, response.asset.id),
        response.asset
      );
      chosen.tracked.track(response.asset.id);
      const result = describeResponse(response, promotion);
      setResults((current) => ({ ...current, [spec.id]: result }));
      if (response.created !== false) setRequestedWork(true);
      void client.invalidateQueries({ queryKey: queryKeys.canonicalScene(scene.id) });
      void client.invalidateQueries({ queryKey: queryKeys.catalogArtwork(target) });
    } catch {
      setResults((current) => ({
        ...current,
        [spec.id]: { tone: 'alert', text: t`Could not be queued. Try again.` },
      }));
    } finally {
      setBusy((current) => {
        const next = new Set(current);
        next.delete(spec.id);
        return next;
      });
    }
  };
  const usable = (spec: OutputSpec) => !spec.disabledReason && !spec.tracked.statusUnknown;
  const missing = specs.filter((spec) => usable(spec) && needsGeneration(spec.state));
  const runAll = async (mode: 'missing' | 'replace') => {
    setBulk(mode);
    setResults({});
    try {
      for (const spec of specs) {
        if (!usable(spec)) continue;
        if (spec.state === 'running') {
          setResults((current) => ({
            ...current,
            [spec.id]: { tone: 'status', text: t`Already running.` },
          }));
          continue;
        }
        // Generate all missing also moves queued work to the front.
        if (mode === 'missing' && spec.state === 'ready') continue;
        await run(spec, mode === 'replace');
      }
    } finally {
      setBulk(undefined);
    }
  };
  const footerDisabled =
    Boolean(bulk) || busy.size > 0 || cover.isPending || !rendition || !available(rendition);

  return (
    <section aria-label={heading}>
      <h3 className="text-base font-medium text-pearl-100">{heading}</h3>
      <div className="mt-4 flex flex-wrap items-end gap-3">
        <label className="min-w-0 flex-1 basis-56 text-sm text-pearl-300">
          {t`Media version`}
          <select
            value={renditionId}
            onChange={(event) => setRenditionId(event.target.value)}
            className="mt-2 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
          >
            {renditions.map((item, index) => (
              <option key={item.id} value={item.id}>
                {item.label || t`Version ${index + 1}`}
                {item.width ? ` · ${item.width} × ${item.height}` : ''}
              </option>
            ))}
          </select>
        </label>
        <button
          type="button"
          title={t`Rescan the attached source files`}
          disabled={rescan.isPending || !renditions.some(available)}
          onClick={() => rescan.mutate()}
          className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
        >
          {rescan.isPending ? t`Queueing…` : isFilm ? t`Rescan film` : t`Rescan scene`}
        </button>
      </div>
      {rescan.data && (
        <p role="status" className="mt-2 text-sm text-pearl-300">
          {rescan.data.queued === 1
            ? t`Queued 1 targeted scan.`
            : t`Queued ${rescan.data.queued} targeted scans.`}{' '}
          {rescan.data.reused > 0 ? t`Reused ${rescan.data.reused} existing jobs.` : null}
        </p>
      )}
      {rescan.isError && (
        <p role="alert" className="mt-2 text-sm text-crimson-300">
          {isFilm
            ? t`The film rescan could not be queued. Check Activity for details.`
            : t`The scene rescan could not be queued. Check Activity for details.`}
        </p>
      )}
      <ul
        aria-label={isFilm ? t`Film media outputs` : t`Scene media outputs`}
        className="mt-4 divide-y divide-noir-700 border-y border-noir-700"
      >
        {specs.map((spec) => (
          <OutputRow
            key={`${spec.id}:${renditionId}`}
            spec={spec}
            busy={busy.has(spec.id) || Boolean(bulk)}
            result={results[spec.id]}
            onAction={() => void run(spec, false)}
            option={
              spec.id === 'thumbnail' && offerAutomaticFrame ? (
                <AutomaticFrameCoverOption
                  client={client}
                  scene={scene}
                  target={target}
                  disabledReason={spec.disabledReason}
                  busy={busy.has('automaticFrame') || Boolean(bulk)}
                  result={results.automaticFrame}
                  onRun={(option) => void run(option, false)}
                />
              ) : undefined
            }
            secondaryResult={
              spec.id !== 'thumbnail'
                ? undefined
                : currentFrame.isSuccess
                  ? { tone: 'status', text: t`Current frame queued.` }
                  : currentFrame.isError
                    ? { tone: 'alert', text: t`The current frame could not be queued. Try again.` }
                    : undefined
            }
            secondary={
              spec.id === 'thumbnail' ? (
                <>
                  {cover.isError && (
                    <button
                      type="button"
                      onClick={() => void cover.refetch()}
                      className="min-h-[44px] rounded-md px-3 text-sm text-pearl-300 underline underline-offset-4 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                    >{t`Retry cover status`}</button>
                  )}
                  <button
                    type="button"
                    disabled={!currentFrameAvailable || currentFrame.isPending || cover.isPending}
                    onClick={() => currentFrame.mutate()}
                    aria-label={
                      playbackPosition
                        ? t`Use current frame at ${playbackTimeLabel(playbackPosition.timestampMs)}`
                        : isFilm
                          ? t`Play the film to choose a current frame`
                          : t`Play the scene to choose a current frame`
                    }
                    className="min-h-[44px] rounded-md px-3 text-sm text-pearl-300 underline-offset-4 hover:text-pearl-100 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    {playbackPosition
                      ? t`Use current frame · ${playbackTimeLabel(playbackPosition.timestampMs)}`
                      : isFilm
                        ? t`Play film for current frame`
                        : t`Play scene for current frame`}
                  </button>
                </>
              ) : undefined
            }
          />
        ))}
      </ul>
      <div className="mt-4 flex flex-wrap items-center gap-3">
        <button
          type="button"
          disabled={footerDisabled || missing.length === 0}
          onClick={() => void runAll('missing')}
          className="min-h-[44px] rounded-md bg-crimson-600 px-4 text-sm font-medium text-white hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
        >
          {bulk === 'missing' ? t`Queueing…` : t`Generate all missing`}
        </button>
        {confirmingReplace ? (
          <div
            role="group"
            aria-label={t`Confirm regenerating all outputs`}
            className="flex flex-wrap items-center gap-2"
          >
            <span className="text-sm text-pearl-300">{t`Replace every output, ready ones too?`}</span>
            <button
              ref={confirmButton}
              type="button"
              onClick={() => {
                setConfirmingReplace(false);
                void runAll('replace');
              }}
              className="min-h-[44px] rounded-md bg-crimson-600 px-3 text-sm font-medium text-white hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >{t`Regenerate all`}</button>
            <button
              type="button"
              onClick={() => setConfirmingReplace(false)}
              className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >{t`Cancel`}</button>
          </div>
        ) : (
          <button
            ref={regenerateAllButton}
            type="button"
            disabled={footerDisabled}
            onClick={() => setConfirmingReplace(true)}
            className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
          >
            {bulk === 'replace' ? t`Queueing…` : t`Regenerate all`}
          </button>
        )}
      </div>
      <p role="status" className="mt-2 text-sm text-pearl-400 empty:hidden">
        {requestedWork && processing.data?.paused === true
          ? t`Background processing is paused; these requests still run now.`
          : ''}
      </p>
      {rendition && (
        <SceneAdvancedGeneration
          key={rendition.id}
          scene={scene}
          rendition={rendition}
          disabledReason={seekDisabled}
        />
      )}
    </section>
  );
}
