import React, { useEffect, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';
import { EyeIcon, EyeSlashIcon, FolderOpenIcon } from '@heroicons/react/24/outline';
import { useMutation, useQuery } from '@tanstack/react-query';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import AdminErrorNotice from './AdminErrorNotice';
import LibrarySelect from './LibrarySelect';
import {
  exportCatalog,
  type CatalogImportReceipt,
} from '../../../platform/admin/catalogTransferApi';
import type {
  CreateLibrarySourceInput,
  LibrarySource,
} from '../../../platform/admin/librarySourcesApi';
import {
  planStashConnection,
  planStashImport,
  testStashConnection,
} from '../../../platform/admin/stashImportApi';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  applyStashMigrationMutation,
  importCatalogMutation,
  type ImportCatalogVariables,
  type StashMigration,
} from '../../../platform/admin/catalogTransferQueries';
import {
  createLibrarySourceMutation,
  librarySourcesQuery,
} from '../../../platform/admin/librarySourcesQueries';
import type {
  PortableCatalogImportResult,
  PortableCatalogSnapshot,
  StashConnectionApplyRequestWritable,
  StashConnectionPreview,
  StashConnectionPreviewGroup,
  StashConnectionResult,
  StashImportAction,
  StashImportRequest,
} from '../../../platform/velvet/generated';
import { VelvetSdkError } from '../../../platform/velvet/sdkTransport';
import SourceDirectoryPicker from './SourceDirectoryPicker';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

interface ImportVariables extends ImportCatalogVariables {
  inputRevision: number;
}

const parseRemapLines = (value: string): Record<string, string> => {
  const lines = value
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean);
  if (lines.length > 100) throw new Error('too_many_remaps');
  const result: Record<string, string> = {};
  for (const line of lines) {
    if (line.length > 2048) throw new Error('remap_too_long');
    const separator = line.indexOf('=');
    const from = line.slice(0, separator).trim();
    const to = line.slice(separator + 1).trim();
    if (separator < 1 || !from || !to || Object.hasOwn(result, from)) {
      throw new Error('invalid_remap');
    }
    result[from] = to;
  }
  return result;
};

interface StashRootMapping {
  id: number;
  oldRoot: string;
  sourceId: string;
  prefix: string;
}

const exclusionKindLabel = (kind: string): string => {
  switch (kind) {
    case 'embedded_cover':
      return t`Embedded covers`;
    case 'file':
      return t`Files`;
    case 'missing_reference':
      return t`Missing references`;
    case 'scene':
      return t`Scenes without files`;
    case 'untitled_scene':
      return t`Untitled`;
    case 'marker':
      return t`Markers`;
    default:
      return kind.replaceAll('_', ' ');
  }
};

const exclusionReasonLabel = (reason: string): string => {
  switch (reason) {
    case 'no explicit source/path remap':
      return t`The file was not mapped to a Velvet location.`;
    case 'target inventory has no unique available byte identity':
      return t`No unique available file matched this path.`;
    case 'target blob identity is unavailable':
      return t`The matching file identity could not be loaded.`;
    case 'target path is discovered but byte verification is still pending':
      return t`The file was found and is waiting for byte verification. Run this preview again as scanning progresses.`;
    case 'scene has no remapped available file':
      return t`The scene had no available mapped file.`;
    case 'scene has no title in Stash':
      return t`These scenes have no title in Stash. Add one there before you import, then preview again.`;
    case 'markers are not read over a connection':
      return t`Markers are not read over the connection. To bring them along, import the export ZIP instead.`;
    case 'referenced entity is absent from the pinned export':
      return t`The referenced performer, studio, or tag was absent from the Stash export.`;
    case 'embedded bytes are not treated as a generated-cache filename; artwork can be regenerated or selected after import':
      return t`Embedded Stash artwork is skipped; Velvet can regenerate or select artwork after import.`;
    default:
      return reason;
  }
};

// The server's own words where they say what to do; anything else stays general.
const stashRefusal = (error: unknown): string | null =>
  error instanceof VelvetSdkError &&
  (error.code === 'unsupported_stash_version' || error.code === 'stash_already_imported')
    ? error.message
    : null;

const summarizeExclusions = (
  actions: Array<StashImportAction>
): Array<StashConnectionPreviewGroup> => {
  const groups = new Map<string, StashConnectionPreviewGroup>();
  for (const action of actions) {
    const key = `${action.kind}\0${action.reason}`;
    const group = groups.get(key) ?? {
      kind: action.kind,
      reason: action.reason,
      count: 0,
      examples: [],
    };
    group.count += 1;
    if (action.source && group.examples.length < 3 && !group.examples.includes(action.source)) {
      group.examples.push(action.source);
    }
    groups.set(key, group);
  }
  return [...groups.values()].sort(
    (left, right) => left.kind.localeCompare(right.kind) || left.reason.localeCompare(right.reason)
  );
};

// This colocated helper is exported for the migration regression tests.
// eslint-disable-next-line react-refresh/only-export-components
export const deriveStashDeploymentKey = (endpoint: string, archive: File | null): string => {
  let candidate = '';
  const trimmedEndpoint = endpoint.trim();
  if (trimmedEndpoint) {
    try {
      const parsed = new URL(
        trimmedEndpoint.includes('://') ? trimmedEndpoint : `http://${trimmedEndpoint}`
      );
      candidate = parsed.host;
    } catch {
      candidate = '';
    }
  }
  if (!candidate && archive) candidate = archive.name.replace(/\.[^.]+$/, '');
  return (
    candidate
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-+|-+$/g, '')
      .slice(0, 80) || 'stash'
  );
};

const readArchiveBase64 = (file: File): Promise<string> => {
  if (file.size > 64 * 1024 * 1024) return Promise.reject(new Error('archive_too_large'));
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      const encoded = typeof reader.result === 'string' ? reader.result.split(',', 2)[1] : '';
      if (!encoded) reject(new Error('archive_read_failed'));
      else resolve(encoded);
    };
    reader.onerror = () => reject(new Error('archive_read_failed'));
    reader.readAsDataURL(file);
  });
};

export const StashImportPanel: React.FC<{ libraryId: string }> = ({ libraryId }) => {
  const [isExpanded, setIsExpanded] = useState(false);
  const [migrationMode, setMigrationMode] = useState<'connection' | 'archive'>('connection');
  const [endpoint, setEndpoint] = useState('http://host.docker.internal:9999');
  const [apiKey, setApiKey] = useState('');
  const [apiKeyVisible, setAPIKeyVisible] = useState(false);
  const [archive, setArchive] = useState<File | null>(null);
  const [newLocationMappingId, setNewLocationMappingId] = useState<number | null>(null);
  const [newLocationName, setNewLocationName] = useState('');
  const [newLocationPath, setNewLocationPath] = useState('');
  const [showDirectoryPicker, setShowDirectoryPicker] = useState(false);
  const [mappings, setMappings] = useState<StashRootMapping[]>([
    { id: 1, oldRoot: '', sourceId: '', prefix: '' },
  ]);
  const [plannedRequest, setPlannedRequest] = useState<StashImportRequest | null>(null);
  const [plannedConnection, setPlannedConnection] =
    useState<StashConnectionApplyRequestWritable | null>(null);
  const [confirmed, setConfirmed] = useState(false);
  const [previewChanged, setPreviewChanged] = useState(false);
  const inputRevisionRef = useRef(0);
  const connectionRevisionRef = useRef(0);
  const sources = useQuery({
    ...librarySourcesQuery(libraryId),
    enabled: Boolean(libraryId) && isExpanded,
  });

  useEffect(() => {
    const firstSourceId = sources.data?.[0]?.id;
    if (!firstSourceId) return;
    setMappings((current) =>
      current.map((mapping) =>
        mapping.sourceId ? mapping : { ...mapping, sourceId: firstSourceId }
      )
    );
  }, [sources.data]);

  const resetPlanState = () => {
    setPlannedRequest(null);
    setPlannedConnection(null);
    setConfirmed(false);
    setPreviewChanged(false);
    planning.reset();
    applying.reset();
  };

  const invalidatePlan = () => {
    inputRevisionRef.current += 1;
    resetPlanState();
  };

  const connectionTesting = useMutation({
    mutationFn: (variables: { revision: number; endpoint: string; apiKey: string }) =>
      testStashConnection(libraryId, {
        endpoint: variables.endpoint,
        apiKey: variables.apiKey,
      }),
    onSuccess: (connection: StashConnectionResult, variables) => {
      if (variables.revision !== connectionRevisionRef.current) return;
      setMappings(
        (connection.mediaRoots.length ? connection.mediaRoots : ['']).map((root, index) => ({
          id: index + 1,
          oldRoot: root,
          sourceId: sources.data?.[0]?.id ?? '',
          prefix: '',
        }))
      );
      invalidatePlan();
    },
  });

  const planning = useMutation({
    mutationFn: async (revision: number) => {
      if (revision !== inputRevisionRef.current) throw new Error('stale_input');
      const validMappings = mappings.filter(
        (mapping) => mapping.oldRoot.trim() && mapping.sourceId
      );
      if (validMappings.length === 0) throw new Error('mapping_required');
      const sourceRemap = Object.fromEntries(
        validMappings.map((mapping) => [mapping.oldRoot.trim(), mapping.sourceId])
      );
      const pathRemap = Object.fromEntries(
        validMappings.map((mapping) => [mapping.oldRoot.trim(), mapping.prefix.trim()])
      );
      if (migrationMode === 'connection') {
        const request = {
          endpoint: endpoint.trim(),
          apiKey,
          deploymentKey: deploymentKey.trim(),
          sourceRemap,
          pathRemap,
        };
        const plan = await planStashConnection(libraryId, request);
        return {
          plan,
          request: null,
          connectionRequest: { ...request, expectedDigest: plan.digest },
        };
      }
      if (!archive) throw new Error('archive_required');
      const request: StashImportRequest = {
        deploymentKey: deploymentKey.trim(),
        archiveBase64: await readArchiveBase64(archive),
        sourceRemap,
        pathRemap,
      };
      const fullPlan = await planStashImport(libraryId, request);
      const plan: StashConnectionPreview = {
        sourceVersion: fullPlan.sourceVersion,
        digest: fullPlan.digest,
        creates: fullPlan.creates.length,
        associations: fullPlan.associations.length,
        remaps: fullPlan.remaps.length,
        ambiguities: fullPlan.ambiguities.length,
        exclusions: fullPlan.exclusions.length,
        unsupported: fullPlan.unsupported.length,
        pendingVerification: fullPlan.exclusions.filter(
          (action) =>
            action.reason === 'target path is discovered but byte verification is still pending'
        ).length,
        exclusionGroups: summarizeExclusions(fullPlan.exclusions),
      };
      return {
        plan,
        request: { ...request, expectedDigest: fullPlan.digest },
        connectionRequest: null,
      };
    },
    onSuccess: ({ request, connectionRequest }, revision) => {
      if (revision !== inputRevisionRef.current) return;
      setPlannedRequest(request);
      setPlannedConnection(connectionRequest);
      setPreviewChanged(false);
    },
  });
  const plannedMigration: StashMigration | null = plannedRequest
    ? { kind: 'archive', request: plannedRequest }
    : plannedConnection
      ? { kind: 'connection', request: plannedConnection }
      : null;
  const applying = useAdminMutation(applyStashMigrationMutation, {
    onSuccess: () => setConfirmed(false),
    onError: (error) => {
      if (
        error instanceof VelvetSdkError &&
        (error.code === 'stash_preview_changed' || error.code === 'stash_verification_pending')
      ) {
        setPlannedConnection(null);
        setConfirmed(false);
        setPreviewChanged(true);
        planning.reset();
      }
    },
  });

  const closeNewLocation = () => {
    setNewLocationMappingId(null);
    setNewLocationName('');
    setNewLocationPath('');
    setShowDirectoryPicker(false);
  };

  const creatingLocation = useAdminMutation<
    LibrarySource,
    { libraryId: string; input: CreateLibrarySourceInput; mappingId: number }
  >(createLibrarySourceMutation, {
    onSuccess: (created, variables) => {
      setMappings((current) =>
        current.map((mapping) =>
          mapping.id === variables.mappingId ? { ...mapping, sourceId: created.id } : mapping
        )
      );
      invalidatePlan();
      closeNewLocation();
    },
  });

  const updateMapping = (id: number, patch: Partial<StashRootMapping>) => {
    setMappings((current) =>
      current.map((mapping) => (mapping.id === id ? { ...mapping, ...patch } : mapping))
    );
    invalidatePlan();
  };

  const connectionIsCurrent =
    connectionTesting.variables?.revision === connectionRevisionRef.current &&
    Boolean(connectionTesting.data);
  // Planning needs at least one Stash folder mapped to a Velvet location (see planning above).
  // Location sources load separately, so a folder can appear before its location is chosen.
  const hasValidMapping = mappings.some((mapping) => mapping.oldRoot.trim() && mapping.sourceId);
  const plan = planning.variables === inputRevisionRef.current ? planning.data?.plan : undefined;
  const deploymentKey = deriveStashDeploymentKey(
    migrationMode === 'connection' ? endpoint : '',
    archive
  );

  return (
    <>
      <details
        className="mt-8 border-t border-noir-700 pt-5"
        onToggle={(event) => setIsExpanded(event.currentTarget.open)}
      >
        <summary className="flex min-h-[44px] cursor-pointer items-center text-base font-medium text-pearl-100">
          {t`Migrate from Stash`}
        </summary>
        <div className="pb-2">
          <p className="mt-1 max-w-3xl text-sm text-pearl-500">
            {t`Connect read-only to Stash (v0.31.1, v0.32.0, v0.32.1), preview every change, then import the exact previewed snapshot. Velvet never modifies your Stash installation.`}
          </p>
          <p className="mt-1 max-w-3xl text-xs text-pearl-500">
            {t`The connection migrates scenes, performers, studios, tags, groups, and their media-file links. The export ZIP remains available as a fallback.`}
          </p>
          <p className="mt-1 max-w-3xl text-xs text-pearl-500">
            {t`Existing provider IDs are kept. When ThePornDB or TMDB is connected, Velvet also checks imported scenes that are missing that service's ID.`}
          </p>
          <div className="mt-4 flex flex-wrap gap-2" role="group" aria-label={t`Migration source`}>
            <button
              type="button"
              onClick={() => {
                setMigrationMode('connection');
                invalidatePlan();
              }}
              className={`min-h-[44px] rounded-md border px-4 text-sm ${migrationMode === 'connection' ? 'border-crimson-500 bg-crimson-950 text-pearl-100' : 'border-noir-600 text-pearl-300'}`}
            >
              {t`Connect to Stash`}
            </button>
            <button
              type="button"
              onClick={() => {
                setMigrationMode('archive');
                invalidatePlan();
              }}
              className={`min-h-[44px] rounded-md border px-4 text-sm ${migrationMode === 'archive' ? 'border-crimson-500 bg-crimson-950 text-pearl-100' : 'border-noir-600 text-pearl-300'}`}
            >
              {t`Upload export ZIP`}
            </button>
          </div>
          <div className="mt-4 grid gap-4 sm:grid-cols-2">
            {migrationMode === 'archive' ? (
              <label className="text-sm text-pearl-300 sm:col-span-2">
                {t`Stash JSON export ZIP`}
                <input
                  type="file"
                  accept="application/zip,.zip"
                  onChange={(event) => {
                    setArchive(event.target.files?.[0] ?? null);
                    invalidatePlan();
                  }}
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 py-2 text-sm text-pearl-200 file:me-3 file:rounded-md file:border-0 file:bg-noir-700 file:px-3 file:py-1.5 file:text-pearl-100"
                />
              </label>
            ) : (
              <>
                <div className="text-sm text-pearl-300 sm:col-span-2">
                  <label htmlFor="stash-migration-url">{t`Stash URL`}</label>
                  <input
                    id="stash-migration-url"
                    value={endpoint}
                    onChange={(event) => {
                      setEndpoint(event.target.value);
                      connectionRevisionRef.current += 1;
                      connectionTesting.reset();
                      invalidatePlan();
                    }}
                    className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
                  />
                  <span className="mt-1 block text-xs text-pearl-500">
                    {t`Enter the Stash address. Velvet adds /graphql automatically.`}
                  </span>
                </div>
                <div className="text-sm text-pearl-300 sm:col-span-2">
                  <label htmlFor="stash-migration-api-key">{t`Stash API key`}</label>
                  <div className="relative mt-1">
                    <input
                      id="stash-migration-api-key"
                      type={apiKeyVisible ? 'text' : 'password'}
                      value={apiKey}
                      autoComplete="off"
                      autoCapitalize="none"
                      spellCheck={false}
                      data-1p-ignore
                      data-lpignore="true"
                      data-form-type="other"
                      onChange={(event) => {
                        setApiKey(event.target.value);
                        connectionRevisionRef.current += 1;
                        connectionTesting.reset();
                        invalidatePlan();
                      }}
                      className="min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 pe-12 text-pearl-100"
                    />
                    <button
                      type="button"
                      aria-label={apiKeyVisible ? t`Hide API key` : t`Show API key`}
                      aria-pressed={apiKeyVisible}
                      disabled={!apiKey}
                      onClick={() => setAPIKeyVisible((value) => !value)}
                      className="absolute inset-y-0 end-0 inline-flex w-11 items-center justify-center text-pearl-400 disabled:opacity-45"
                    >
                      {apiKeyVisible ? (
                        <EyeSlashIcon className="h-5 w-5" aria-hidden="true" />
                      ) : (
                        <EyeIcon className="h-5 w-5" aria-hidden="true" />
                      )}
                    </button>
                  </div>
                  <span className="mt-1 block text-xs text-pearl-500">
                    {t`Use the API key from Stash Settings, not a StashDB or ThePornDB key.`}
                  </span>
                </div>
                <div className="sm:col-span-2 flex flex-wrap items-center gap-3">
                  <button
                    type="button"
                    disabled={!endpoint.trim() || !apiKey || connectionTesting.isPending}
                    onClick={() =>
                      connectionTesting.mutate({
                        revision: connectionRevisionRef.current,
                        endpoint: endpoint.trim(),
                        apiKey,
                      })
                    }
                    className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 disabled:opacity-45"
                  >
                    {connectionTesting.isPending ? t`Testing…` : t`Test connection`}
                  </button>
                  {connectionIsCurrent && connectionTesting.data ? (
                    <span
                      role="status"
                      className="text-sm text-emerald-300"
                    >{t`Connected to Stash ${connectionTesting.data.version}`}</span>
                  ) : null}
                  {connectionTesting.isError &&
                  connectionTesting.variables?.revision === connectionRevisionRef.current ? (
                    <AdminErrorNotice
                      compact
                      summary={t`Velvet could not connect. Check the URL and API key, then try again.`}
                      detail={
                        connectionTesting.error instanceof Error
                          ? connectionTesting.error.message
                          : null
                      }
                    />
                  ) : null}
                </div>
              </>
            )}
          </div>

          <div className="mt-5">
            <div>
              <h4 className="text-sm font-medium text-pearl-200">{t`Media folders`}</h4>
              <p className="mt-1 text-xs text-pearl-500">
                {t`For each Stash folder, choose the Velvet location that contains those same files. Velvet will not move or copy files.`}
              </p>
            </div>
            <div className="mt-3 space-y-3">
              {mappings.map((mapping) => (
                <div
                  key={mapping.id}
                  className="border-b border-noir-700 pb-3 last:border-b-0 last:pb-0"
                >
                  <div className="grid gap-2 sm:grid-cols-[1.2fr_1fr_1fr_auto]">
                    <label className="text-xs text-pearl-400">
                      {t`Stash folder`}
                      <input
                        value={mapping.oldRoot}
                        onChange={(event) =>
                          updateMapping(mapping.id, { oldRoot: event.target.value })
                        }
                        placeholder="/old/media"
                        className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
                      />
                    </label>
                    <div className="text-xs text-pearl-400">
                      <label htmlFor={`stash-location-${mapping.id}`}>{t`Velvet location`}</label>
                      <select
                        id={`stash-location-${mapping.id}`}
                        value={
                          newLocationMappingId === mapping.id ? '__create__' : mapping.sourceId
                        }
                        onChange={(event) => {
                          if (event.target.value === '__create__') {
                            setNewLocationMappingId(mapping.id);
                            setNewLocationName('');
                            setNewLocationPath('');
                            creatingLocation.reset();
                            return;
                          }
                          updateMapping(mapping.id, { sourceId: event.target.value });
                        }}
                        className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
                      >
                        <option value="">{t`Choose location`}</option>
                        {sources.data?.map((source) => (
                          <option key={source.id} value={source.id}>
                            {source.name} — {source.locator}
                          </option>
                        ))}
                        <option value="__create__">{t`Create new location…`}</option>
                      </select>
                    </div>
                    <label className="text-xs text-pearl-400">
                      {t`Folder inside location`}
                      <input
                        value={mapping.prefix}
                        onChange={(event) =>
                          updateMapping(mapping.id, { prefix: event.target.value })
                        }
                        placeholder={t`Optional relative folder`}
                        className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
                      />
                    </label>
                    <button
                      type="button"
                      disabled={mappings.length === 1}
                      onClick={() => {
                        setMappings((current) => current.filter((item) => item.id !== mapping.id));
                        invalidatePlan();
                      }}
                      className="min-h-[44px] self-end px-3 text-sm text-pearl-400 disabled:invisible"
                    >
                      {t`Remove`}
                    </button>
                  </div>

                  {newLocationMappingId === mapping.id ? (
                    <form
                      aria-label={t`Add a Velvet location`}
                      className="mt-3 grid gap-3 rounded-md border border-noir-700 bg-noir-900 p-3 lg:grid-cols-[1fr_1.4fr_auto] lg:items-end"
                      onSubmit={(event) => {
                        event.preventDefault();
                        const name = newLocationName.trim();
                        const path = newLocationPath.trim();
                        if (!name || !path || creatingLocation.isPending) return;
                        creatingLocation.mutate({
                          libraryId,
                          mappingId: mapping.id,
                          input: { name, kind: 'filesystem', locator: path, enabled: true },
                        });
                      }}
                    >
                      <div className="lg:col-span-3">
                        <h5 className="text-sm font-medium text-pearl-200">
                          {t`Add a Velvet location`}
                        </h5>
                        <p className="mt-1 text-xs text-pearl-500">
                          {t`Use the folder path as Velvet sees it on this server.`}
                        </p>
                      </div>
                      <label className="text-xs text-pearl-400">
                        {t`Location name`}
                        <input
                          value={newLocationName}
                          onChange={(event) => setNewLocationName(event.target.value)}
                          maxLength={120}
                          autoComplete="off"
                          placeholder={t`Imported VR`}
                          className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-sm text-pearl-100"
                        />
                      </label>
                      <div className="text-xs text-pearl-400">
                        <label htmlFor={`stash-new-location-path-${mapping.id}`}>
                          {t`Server folder`}
                        </label>
                        <div className="mt-1 flex flex-col gap-2 sm:flex-row">
                          <input
                            id={`stash-new-location-path-${mapping.id}`}
                            value={newLocationPath}
                            onChange={(event) => setNewLocationPath(event.target.value)}
                            maxLength={4096}
                            autoComplete="off"
                            spellCheck={false}
                            placeholder="/media/imported"
                            className="min-h-[44px] min-w-0 flex-1 rounded-md border border-noir-600 bg-noir-850 px-3 font-mono text-sm text-pearl-100"
                          />
                          <button
                            type="button"
                            onClick={() => setShowDirectoryPicker(true)}
                            className="flex min-h-[44px] shrink-0 items-center justify-center gap-2 rounded-md border border-noir-600 px-3 text-sm text-pearl-300 hover:bg-noir-800 hover:text-pearl-100"
                          >
                            <FolderOpenIcon className="h-4 w-4" aria-hidden="true" />
                            {t`Browse server`}
                          </button>
                        </div>
                      </div>
                      <div className="flex flex-wrap gap-2 sm:justify-end">
                        <button
                          type="button"
                          onClick={closeNewLocation}
                          className="min-h-[44px] rounded-md px-3 text-sm text-pearl-400 hover:bg-noir-800 hover:text-pearl-100"
                        >
                          {t`Cancel`}
                        </button>
                        <button
                          type="submit"
                          disabled={
                            !newLocationName.trim() ||
                            !newLocationPath.trim() ||
                            creatingLocation.isPending
                          }
                          className="min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm font-medium text-pearl-50 disabled:opacity-45"
                        >
                          {creatingLocation.isPending ? t`Creating…` : t`Create and use location`}
                        </button>
                      </div>
                      {creatingLocation.isError ? (
                        <p role="alert" className="text-sm text-crimson-300 lg:col-span-3">
                          {t`The location could not be created. Check the name and server folder, then try again.`}
                        </p>
                      ) : null}
                      <p className="text-xs text-pearl-500 lg:col-span-3">
                        {t`This registers the folder only. Nothing is imported until you preview and confirm the migration.`}
                      </p>
                    </form>
                  ) : null}
                </div>
              ))}
            </div>
            <button
              type="button"
              disabled={mappings.length >= 10}
              onClick={() => {
                setMappings((current) => [
                  ...current,
                  {
                    id: Math.max(...current.map((item) => item.id)) + 1,
                    oldRoot: '',
                    sourceId: sources.data?.[0]?.id ?? '',
                    prefix: '',
                  },
                ]);
                invalidatePlan();
              }}
              className="mt-2 min-h-[44px] text-sm text-pearl-300 underline disabled:opacity-40"
            >
              {t`Add another folder`}
            </button>
          </div>

          {sources.isError ? (
            <p role="alert" className="mt-4 text-sm text-crimson-300">
              {t`Library locations could not be loaded.`}
            </p>
          ) : null}
          <button
            type="button"
            disabled={
              !libraryId ||
              (migrationMode === 'archive' ? !archive : !connectionIsCurrent) ||
              !hasValidMapping ||
              planning.isPending ||
              applying.isPending
            }
            onClick={() => planning.mutate(inputRevisionRef.current)}
            className="mt-4 min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 disabled:opacity-45"
          >
            {planning.isPending ? t`Reading Stash…` : t`Preview Stash migration`}
          </button>
          {planning.isError && planning.variables === inputRevisionRef.current ? (
            <p role="alert" className="mt-3 text-sm text-crimson-300">
              {stashRefusal(planning.error) ??
                t`Velvet could not prepare the Stash migration preview.`}
            </p>
          ) : null}
          {previewChanged ? (
            <p role="alert" className="mt-3 text-sm text-amber-200">
              {t`Stash changed after this preview. Preview the migration again before importing.`}
            </p>
          ) : null}

          {plan ? (
            <div className="mt-4 rounded-md border border-noir-700 bg-noir-850 p-4">
              <h4 className="text-sm font-medium text-pearl-100">{t`Stash import preview`}</h4>
              <p className="mt-2 text-sm text-pearl-300">
                {plan.creates} {t`new records`} · {plan.associations} {t`relationships`} ·{' '}
                {plan.remaps} {t`path changes`}
              </p>
              {plan.ambiguities || plan.unsupported || plan.exclusions ? (
                <p className="mt-2 text-sm text-amber-200">
                  {plan.ambiguities} {t`need review`} · {plan.unsupported} {t`unsupported`} ·{' '}
                  {plan.exclusions} {t`excluded`}
                </p>
              ) : null}
              {plan.exclusionGroups.length ? (
                <div className="mt-4 border-t border-noir-700 pt-3">
                  <h5 className="text-xs font-medium uppercase tracking-wide text-pearl-400">
                    {t`Excluded from import`}
                  </h5>
                  <ul
                    className="mt-2 divide-y divide-noir-700"
                    aria-label={t`Excluded from import`}
                  >
                    {plan.exclusionGroups.map((group) => (
                      <li
                        key={`${group.kind}:${group.reason}`}
                        className="py-3 first:pt-0 last:pb-0"
                      >
                        <div className="flex items-baseline justify-between gap-4">
                          <span className="text-sm font-medium text-pearl-100">
                            {exclusionKindLabel(group.kind)}
                          </span>
                          <span className="tabular-nums text-sm text-amber-200">
                            {new Intl.NumberFormat(getFormattingLocale()).format(group.count)}
                          </span>
                        </div>
                        <p className="mt-1 text-xs text-pearl-500">
                          {exclusionReasonLabel(group.reason)}
                        </p>
                        {group.examples.length ? (
                          <details className="mt-1.5 text-xs text-pearl-400">
                            <summary className="flex min-h-[44px] cursor-pointer items-center py-1.5">
                              {t`Show examples`}
                            </summary>
                            <ul className="space-y-1 pb-1 font-mono text-xs text-pearl-500">
                              {group.examples.map((example) => (
                                <li key={example} className="break-all">
                                  {example}
                                </li>
                              ))}
                            </ul>
                          </details>
                        ) : null}
                      </li>
                    ))}
                  </ul>
                </div>
              ) : null}
              {plan.pendingVerification ? (
                <p role="status" className="mt-3 text-sm text-amber-200">
                  {t`${plan.pendingVerification} discovered files are still being verified. Import will be available after they finish; you can preview again while scanning progresses.`}
                </p>
              ) : null}
              {applying.data ? (
                <p role="status" className="mt-3 text-sm text-emerald-300">
                  {t`Stash import completed: ${applying.data.sceneCount} scenes and ${applying.data.entityCount} catalog entries.`}
                </p>
              ) : (
                <>
                  <label className="mt-3 flex min-h-[44px] items-center gap-3 text-sm text-pearl-300">
                    <input
                      type="checkbox"
                      checked={confirmed}
                      onChange={(event) => setConfirmed(event.target.checked)}
                    />
                    {t`I understand these totals and want to import this exact plan.`}
                  </label>
                  <button
                    type="button"
                    disabled={
                      !confirmed ||
                      plan.pendingVerification > 0 ||
                      (!plannedRequest && !plannedConnection) ||
                      applying.isPending
                    }
                    onClick={() =>
                      plannedMigration &&
                      applying.mutate({ libraryId, migration: plannedMigration })
                    }
                    className="mt-2 min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm font-medium text-white disabled:opacity-45"
                  >
                    {applying.isPending ? t`Importing…` : t`Import from Stash`}
                  </button>
                </>
              )}
              {applying.isError ? (
                <p role="alert" className="mt-3 text-sm text-crimson-300">
                  {stashRefusal(applying.error) ?? t`The Stash import could not be completed.`}
                </p>
              ) : null}
            </div>
          ) : null}
        </div>
      </details>
      <SourceDirectoryPicker
        isOpen={showDirectoryPicker}
        onClose={() => setShowDirectoryPicker(false)}
        onSelect={setNewLocationPath}
      />
    </>
  );
};

interface CatalogTransferAdminProps {
  showStashMigration?: boolean;
}

const CatalogTransferAdmin: React.FC<CatalogTransferAdminProps> = ({
  showStashMigration = true,
}) => {
  const [libraryId, setLibraryId] = useState('');
  const [document, setDocument] = useState('');
  const [snapshot, setSnapshot] = useState<PortableCatalogSnapshot | null>(null);
  const [receipt, setReceipt] = useState<CatalogImportReceipt | null>(null);
  const [previewLibraryId, setPreviewLibraryId] = useState('');
  const [previewRemaps, setPreviewRemaps] = useState<Pick<
    ImportVariables,
    'sourceRemap' | 'pathRemap'
  > | null>(null);
  const [sourceRemapText, setSourceRemapText] = useState('');
  const [pathRemapText, setPathRemapText] = useState('');
  const [parseError, setParseError] = useState(false);
  const [remapError, setRemapError] = useState(false);
  const [confirmed, setConfirmed] = useState(false);
  const [fileName, setFileName] = useState('');
  const libraryIdRef = useRef(libraryId);
  const inputRevisionRef = useRef(0);

  const invalidatePreview = () => {
    inputRevisionRef.current += 1;
    setReceipt(null);
    setPreviewLibraryId('');
    setPreviewRemaps(null);
    setConfirmed(false);
  };

  useEffect(() => {
    libraryIdRef.current = libraryId;
  }, [libraryId]);

  const libraries = useQuery(librariesQueryOptions());
  useEffect(() => {
    if (!libraryId && libraries.data?.[0]) setLibraryId(libraries.data[0].id);
  }, [libraries.data, libraryId]);

  const exporting = useMutation({
    mutationFn: (targetLibraryId: string) => exportCatalog(targetLibraryId),
    onSuccess: (value, targetLibraryId) => {
      if (targetLibraryId !== libraryIdRef.current) return;
      invalidatePreview();
      const encoded = JSON.stringify(value, null, 2);
      setDocument(encoded);
      setSnapshot(value);
      setParseError(false);
      const href = URL.createObjectURL(new Blob([encoded], { type: 'application/json' }));
      const download = window.document.createElement('a');
      download.href = href;
      download.download = `velvet-catalog-${targetLibraryId}.json`;
      download.click();
      URL.revokeObjectURL(href);
    },
  });
  const importing = useAdminMutation<CatalogImportReceipt, ImportVariables>(importCatalogMutation, {
    onSuccess: (nextReceipt, variables) => {
      if (
        variables.libraryId !== libraryIdRef.current ||
        variables.inputRevision !== inputRevisionRef.current
      )
        return;
      setReceipt(nextReceipt);
      setPreviewLibraryId(variables.libraryId);
      setPreviewRemaps({ sourceRemap: variables.sourceRemap, pathRemap: variables.pathRemap });
      if (!variables.dryRun) setConfirmed(false);
    },
  });

  const preview: PortableCatalogImportResult | null = receipt?.result ?? null;

  const parseDocument = (): PortableCatalogSnapshot | null => {
    try {
      const value = JSON.parse(document) as PortableCatalogSnapshot;
      if (!value || typeof value !== 'object' || !value.manifest || !Array.isArray(value.scenes))
        throw new Error('invalid');
      setSnapshot(value);
      setParseError(false);
      return value;
    } catch {
      setSnapshot(null);
      setReceipt(null);
      setPreviewLibraryId('');
      setPreviewRemaps(null);
      setParseError(true);
      return null;
    }
  };

  const prepareRemaps = (): Pick<ImportVariables, 'sourceRemap' | 'pathRemap'> | null => {
    try {
      const remaps = {
        sourceRemap: parseRemapLines(sourceRemapText),
        pathRemap: parseRemapLines(pathRemapText),
      };
      setRemapError(false);
      return remaps;
    } catch {
      setRemapError(true);
      return null;
    }
  };

  return (
    <section
      id="catalog-transfer"
      className="admin-section-anchor mt-10 border-t border-noir-700 pt-8"
    >
      <h2 className="text-lg font-semibold text-pearl-50">{t`Import / export`}</h2>
      <p className="mt-1 max-w-3xl text-sm text-pearl-500">{t`Download a catalog backup or import one into a library. Video files are not included.`}</p>
      {libraries.isPending ? (
        <p role="status" className="mt-5 text-sm text-pearl-500">{t`Loading library…`}</p>
      ) : null}
      {libraries.isError ? (
        <div role="alert" className="mt-5 text-sm text-crimson-300">
          {t`The library could not be loaded.`}{' '}
          <button type="button" className="underline" onClick={() => void libraries.refetch()}>
            {t`Try again`}
          </button>
        </div>
      ) : null}
      {libraries.isSuccess && libraries.data.length === 0 ? (
        <p className="mt-5 text-sm text-pearl-500">{t`Create a library before transferring a catalog.`}</p>
      ) : null}
      <LibrarySelect
        libraries={libraries.data}
        value={libraryId}
        disabled={importing.isPending}
        className="mt-5 block"
        onChange={(id) => {
          setLibraryId(id);
          setSnapshot(null);
          invalidatePreview();
        }}
      />
      <button
        type="button"
        disabled={!libraryId || exporting.isPending || importing.isPending}
        onClick={() => {
          invalidatePreview();
          exporting.mutate(libraryId);
        }}
        className="mt-3 min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 disabled:opacity-45"
      >
        {exporting.isPending ? t`Exporting…` : t`Download catalog backup`}
      </button>
      <label className="mt-4 grid max-w-xl gap-1.5 text-sm text-pearl-300">
        {t`Import catalog backup`}
        <input
          type="file"
          accept="application/json,.json"
          disabled={importing.isPending}
          onChange={(event) => {
            const file = event.target.files?.[0];
            if (!file) return;
            setFileName(file.name);
            const reader = new FileReader();
            reader.onload = () => {
              setDocument(typeof reader.result === 'string' ? reader.result : '');
              setSnapshot(null);
              invalidatePreview();
            };
            reader.onerror = () => setParseError(true);
            reader.readAsText(file);
          }}
          className="min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 py-2 text-sm text-pearl-200 file:me-3 file:rounded-md file:border-0 file:bg-noir-700 file:px-3 file:py-1.5 file:text-pearl-100"
        />
      </label>
      {fileName ? <p className="mt-2 text-xs text-pearl-500">{fileName}</p> : null}
      <details className="mt-4 max-w-3xl">
        <summary className="min-h-[44px] cursor-pointer text-sm text-pearl-400">
          {t`Advanced import options`}
        </summary>
        <div className="grid gap-3 sm:grid-cols-2">
          <label className="text-xs font-medium text-pearl-400">
            {t`Source ID remaps`}
            <textarea
              value={sourceRemapText}
              disabled={importing.isPending}
              onChange={(event) => {
                setSourceRemapText(event.target.value);
                invalidatePreview();
              }}
              placeholder={t`old-source-id=new-source-id`}
              rows={3}
              className="mt-1 w-full rounded-md border border-noir-600 bg-noir-850 p-3 font-mono text-xs text-pearl-100"
            />
          </label>
          <label className="text-xs font-medium text-pearl-400">
            {t`Path prefix remaps`}
            <textarea
              value={pathRemapText}
              disabled={importing.isPending}
              onChange={(event) => {
                setPathRemapText(event.target.value);
                invalidatePreview();
              }}
              placeholder={t`old/prefix=new/prefix`}
              rows={3}
              className="mt-1 w-full rounded-md border border-noir-600 bg-noir-850 p-3 font-mono text-xs text-pearl-100"
            />
          </label>
        </div>
        <p className="mt-2 text-xs text-pearl-500">
          {t`Use one old=new mapping per line. Preview validates the exact mappings before apply.`}
        </p>
      </details>
      <button
        type="button"
        disabled={!libraryId || !document.trim() || importing.isPending}
        onClick={() => {
          const value = parseDocument();
          const remaps = prepareRemaps();
          if (value && remaps)
            importing.mutate({
              libraryId,
              value,
              dryRun: true,
              inputRevision: inputRevisionRef.current,
              ...remaps,
            });
        }}
        className="mt-3 min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 disabled:opacity-45"
      >
        {importing.isPending ? t`Checking…` : t`Preview import`}
      </button>
      {parseError ? (
        <p
          role="alert"
          className="mt-3 text-sm text-crimson-300"
        >{t`The catalog document is not valid Velvet portable JSON.`}</p>
      ) : null}
      {remapError ? (
        <p role="alert" className="mt-3 text-sm text-crimson-300">
          {t`Each remap must use a unique old=new line.`}
        </p>
      ) : null}
      {exporting.isError || importing.isError ? (
        <p
          role="alert"
          className="mt-3 text-sm text-crimson-300"
        >{t`The catalog transfer could not be completed.`}</p>
      ) : null}
      {preview ? (
        <div className="mt-4 rounded-md border border-noir-700 bg-noir-850 p-4">
          <h3 className="text-sm font-medium text-pearl-100">
            {preview.applied ? t`Import audit result` : t`Import preview`}
          </h3>
          <p className="mt-2 text-sm text-pearl-300">
            {preview.sceneCount} {t`scenes`} · {preview.entityCount} {t`entities`} ·{' '}
            {preview.imageCount} {t`images`} · {preview.galleryCount} {t`galleries`}
          </p>
          <p className="mt-1 text-xs text-pearl-500">
            {preview.conflicts.length} {t`conflicts`} · {preview.missingBlobSha256.length}{' '}
            {t`missing media blobs`}
          </p>
          {preview.conflicts.length ? (
            <ul className="mt-3 space-y-1 text-xs text-amber-200">
              {preview.conflicts.map((conflict) => (
                <li key={`${conflict.kind}:${conflict.id}`}>
                  {conflict.kind} · {conflict.id}: {conflict.reason}
                </li>
              ))}
            </ul>
          ) : null}
          {preview.missingBlobSha256.length ? (
            <div className="mt-3 text-xs text-amber-200">
              <p>{t`Missing blob identities`}</p>
              <ul className="mt-1 space-y-1 font-mono">
                {preview.missingBlobSha256.map((sha256) => (
                  <li key={sha256}>{sha256}</li>
                ))}
              </ul>
            </div>
          ) : null}
          {preview.applied ? (
            <p className="mt-3 text-xs text-pearl-400">
              {receipt?.requestId ? (
                <>
                  {t`Authorization audit request`}:{' '}
                  <span className="font-mono">{receipt.requestId}</span>
                </>
              ) : (
                t`The applied import is recorded in the authorization audit log.`
              )}
            </p>
          ) : null}
          {!preview.applied ? (
            <>
              <label className="mt-3 flex min-h-[44px] items-center gap-3 text-sm text-pearl-300">
                <input
                  type="checkbox"
                  checked={confirmed}
                  onChange={(event) => setConfirmed(event.target.checked)}
                />
                {t`I reviewed this preview and want to apply these canonical changes.`}
              </label>
              <button
                type="button"
                disabled={
                  !confirmed ||
                  !snapshot ||
                  !previewRemaps ||
                  previewLibraryId !== libraryId ||
                  importing.isPending
                }
                onClick={() =>
                  snapshot &&
                  previewRemaps &&
                  importing.mutate({
                    libraryId,
                    value: snapshot,
                    dryRun: false,
                    inputRevision: inputRevisionRef.current,
                    ...previewRemaps,
                  })
                }
                className="mt-2 min-h-[44px] rounded-md bg-crimson-700 px-4 text-sm font-medium text-white disabled:opacity-45"
              >{t`Apply import`}</button>
            </>
          ) : null}
        </div>
      ) : null}
      {showStashMigration ? <StashImportPanel key={libraryId} libraryId={libraryId} /> : null}
    </section>
  );
};

export default CatalogTransferAdmin;
