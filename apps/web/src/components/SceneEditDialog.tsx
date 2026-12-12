import React, { useEffect, useMemo, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useQueries } from '@tanstack/react-query';
import { Tab, TabGroup, TabList, TabPanel, TabPanels } from '@headlessui/react';

import {
  listCatalogEntities,
  listCatalogEntityDirectorySummary,
} from '../platform/admin/catalogEntitiesApi';
import type { CatalogEntity } from '../platform/velvet/canonicalScenesSdk';
import { queryKeys } from '../platform/query/keys';
import ModalDialogShell from './ModalDialogShell';
import EditorPageActions, { type EditorPageActionsProps } from './EditorPageActions';
import UnsavedChangesBar from './UnsavedChangesBar';
import SceneMetadataFields from './SceneMetadataFields';
import CatalogRelationshipField from './CatalogRelationshipField';
import type { SceneLinkSource } from './linkSource';
import PolicyImage from './PolicyImage';
import {
  metadataDraft,
  metadataFields,
  metadataPatch,
  type EditableSceneMetadata,
  type MetadataField,
} from './sceneMetadataDraft';
import type { UpdateCanonicalSceneRequest } from '../platform/velvet/generated';

const sceneEditableRelationshipKinds = ['performer', 'studio', 'tag', 'group'] as const;
type SceneEditableRelationshipKind = (typeof sceneEditableRelationshipKinds)[number];
const emptyExternalAliases: Array<{ namespace: string; externalId: string }> = [];

export interface SceneEditValue extends UpdateCanonicalSceneRequest {
  title: string;
  relationshipIds: Record<SceneEditableRelationshipKind, string[]>;
}

export interface SceneEditDialogProps {
  initialSection?: string;
  isOpen: boolean;
  sceneTitle: string;
  sceneMetadata?: EditableSceneMetadata;
  externalAliases?: Array<{ namespace: string; externalId: string }>;
  libraryId: string;
  relationships: Record<SceneEditableRelationshipKind, CatalogEntity[]>;
  visibleKinds: SceneEditableRelationshipKind[];
  unavailableKinds: SceneEditableRelationshipKind[];
  maintenance?: React.ReactNode;
  artwork?: React.ReactNode;
  subtitles?: React.ReactNode;
  generation?: React.ReactNode;
  mediaDetails?: React.ReactNode;
  isSaving: boolean;
  error?: Error | null;
  onClose: () => void;
  onSave: (value: SceneEditValue) => void;
  presentation?: 'dialog' | 'page';
  poster?: string;
  onDirtyChange?: (dirty: boolean) => void;
}

// Link sources reach the client for administrators only.
/** What a relationship picker shows for a candidate. */
type RelationshipOption = { id: string; name: string };

const linkSources = (entities: CatalogEntity[]): Record<string, SceneLinkSource | undefined> =>
  Object.fromEntries(entities.map((entity) => [entity.id, entity.linkSource]));

const relationshipLabel = (kind: SceneEditableRelationshipKind): string => {
  if (kind === 'performer') return t`Performers`;
  if (kind === 'studio') return t`Studio`;
  if (kind === 'group') return t`Groups`;
  return t`Tags`;
};

const SceneEditDialog: React.FC<SceneEditDialogProps> = ({
  initialSection,
  isOpen,
  sceneTitle,
  sceneMetadata,
  externalAliases = emptyExternalAliases,
  libraryId,
  relationships,
  visibleKinds,
  unavailableKinds,
  maintenance,
  artwork,
  subtitles,
  generation,
  mediaDetails,
  isSaving,
  error,
  onClose,
  onSave,
  presentation = 'dialog',
  poster,
  onDirtyChange,
}) => {
  const isFilm = sceneMetadata?.contentType === 'film';
  const editorTitle = isFilm ? t`Edit film` : t`Edit scene`;
  const [typeOverride, setTypeOverride] =
    useState<UpdateCanonicalSceneRequest['contentTypeOverride']>();
  const [title, setTitle] = useState(sceneTitle);
  const dirtyFields = useRef(new Set<string>());
  const [metadata, setMetadata] = useState(() => metadataDraft(sceneMetadata));
  const [resets, setResets] = useState<MetadataField[]>([]);
  const [validationError, setValidationError] = useState('');
  const [aliases, setAliases] = useState(externalAliases);
  useEffect(() => {
    if (!isOpen) {
      setResets([]);
      setValidationError('');
    }
    const incoming = metadataDraft(sceneMetadata);
    setMetadata((current) => ({
      ...incoming,
      ...Object.fromEntries(
        metadataFields
          .filter((field) => isOpen && dirtyFields.current.has(field))
          .map((field) => [field, current[field]])
      ),
    }));
  }, [isOpen, sceneMetadata]);
  useEffect(() => {
    if (!isOpen) return;
    if (!dirtyFields.current.has('externalAliases')) setAliases(externalAliases);
  }, [externalAliases, isOpen]);
  const [headerActions, setHeaderActions] = useState<HTMLDivElement | null>(null);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [selectedIds, setSelectedIds] = useState<Record<SceneEditableRelationshipKind, string[]>>({
    performer: [],
    studio: [],
    tag: [],
    group: [],
  });
  const [searches, setSearches] = useState<Record<SceneEditableRelationshipKind, string>>({
    performer: '',
    studio: '',
    tag: '',
    group: '',
  });

  useEffect(() => {
    if (!isOpen) {
      dirtyFields.current.clear();
      setTypeOverride(undefined);
      setSearches({ performer: '', studio: '', tag: '', group: '' });
      return;
    }
    if (!dirtyFields.current.has('title')) setTitle(sceneTitle);
    setSelectedIds((current) => ({
      performer: dirtyFields.current.has('performer')
        ? current.performer
        : relationships.performer.map((entity) => entity.id),
      studio: dirtyFields.current.has('studio')
        ? current.studio
        : relationships.studio.map((entity) => entity.id),
      tag: dirtyFields.current.has('tag')
        ? current.tag
        : relationships.tag.map((entity) => entity.id),
      group: dirtyFields.current.has('group')
        ? current.group
        : relationships.group.map((entity) => entity.id),
    }));
  }, [isOpen, relationships, sceneTitle]);

  const candidateQueries = useQueries({
    queries: sceneEditableRelationshipKinds.map((kind) => ({
      // Every kind searches on the server, 50 at a time; performers and studios read summary
      // rows from the entity directory rather than the whole directory.
      queryKey:
        kind === 'performer' || kind === 'studio'
          ? queryKeys.entityDirectorySummary(libraryId, kind, {
              q: searches[kind].trim(),
              limit: 50,
            })
          : ['velvet', 'scene-edit-options', libraryId, kind, searches[kind].trim()],
      queryFn: ({ signal }: { signal: AbortSignal }): Promise<{ items: RelationshipOption[] }> =>
        kind === 'performer' || kind === 'studio'
          ? listCatalogEntityDirectorySummary(libraryId, kind, signal, {
              limit: 50,
              q: searches[kind],
            })
          : listCatalogEntities(libraryId, kind, null, signal, 50, searches[kind].trim()),
      enabled:
        isOpen &&
        visibleKinds.includes(kind) &&
        !unavailableKinds.includes(kind) &&
        Boolean(libraryId),
      staleTime: 60_000,
    })),
  });

  const candidates = useMemo(
    () =>
      Object.fromEntries(
        sceneEditableRelationshipKinds.map((kind, index) => {
          const merged = new Map<string, RelationshipOption>();
          relationships[kind].forEach((entity) => merged.set(entity.id, entity));
          (candidateQueries[index].data?.items ?? []).forEach((entity) =>
            merged.set(entity.id, { id: entity.id, name: entity.name })
          );
          return [kind, Array.from(merged.values())];
        })
      ) as Record<SceneEditableRelationshipKind, RelationshipOption[]>,
    [candidateQueries, relationships]
  );
  const isDirty = dirtyFields.current.size > 0 || resets.length > 0;
  useEffect(() => onDirtyChange?.(isDirty), [isDirty, onDirtyChange]);
  const isPage = presentation === 'page';
  const sections = [
    { id: 'details', label: t`Details` },
    ...(mediaDetails ? [{ id: 'info', label: t`Info` }] : []),
    ...(generation ? [{ id: 'generate', label: t`Generate` }] : []),
    ...(maintenance ? [{ id: 'metadata', label: t`Metadata` }] : []),
    ...(artwork ? [{ id: 'artwork', label: t`Artwork` }] : []),
    ...(subtitles ? [{ id: 'subtitles', label: t`Subtitles` }] : []),
  ];
  const initialIndex = Math.max(
    0,
    sections.findIndex(({ id }) => id === initialSection)
  );
  const [section, setSection] = useState(initialIndex);
  useEffect(() => {
    if (isOpen) setSection(initialIndex);
  }, [initialIndex, isOpen]);
  const metadataFieldsProps = {
    draft: metadata,
    overrides: sceneMetadata?.metadataOverrides ?? [],
    resets,
    onChange: (field: MetadataField, value: (typeof metadata)[MetadataField]) => {
      dirtyFields.current.add(field);
      setMetadata((current) => ({ ...current, [field]: value }));
    },
    onReset: (field: MetadataField) =>
      setResets((current) =>
        current.includes(field) ? current.filter((item) => item !== field) : [...current, field]
      ),
  };
  const relationshipField = (kind: SceneEditableRelationshipKind) => {
    const query = candidateQueries[sceneEditableRelationshipKinds.indexOf(kind)];
    return (
      <fieldset key={kind}>
        <legend className="text-sm font-medium text-pearl-300">{relationshipLabel(kind)}</legend>
        {unavailableKinds.includes(kind) ? (
          <p role="alert" className="mt-2 text-sm text-crimson-300">
            {t`Current ${relationshipLabel(kind).toLowerCase()} could not be loaded. Editing is disabled.`}
          </p>
        ) : (
          <CatalogRelationshipField
            label={relationshipLabel(kind)}
            multiple={kind !== 'studio'}
            selectedIds={selectedIds[kind]}
            sources={linkSources(relationships[kind])}
            removed={
              kind === 'group'
                ? []
                : relationships[kind].filter((entity) => !selectedIds[kind].includes(entity.id))
            }
            entities={candidates[kind]}
            results={candidates[kind]}
            search={searches[kind]}
            isLoading={query.isLoading}
            isError={query.isError}
            disabled={isSaving}
            onSearch={(search) => setSearches((current) => ({ ...current, [kind]: search }))}
            onChange={(ids) => {
              dirtyFields.current.add(kind);
              setSelectedIds((current) => ({ ...current, [kind]: ids }));
            }}
            onRetry={() => query.refetch()}
          />
        )}
      </fieldset>
    );
  };

  const editor = (
    <TabGroup
      selectedIndex={section}
      onChange={setSection}
      className="flex min-h-0 flex-1 flex-col"
    >
      <TabList
        aria-label={isFilm ? t`Film editor sections` : t`Scene editor sections`}
        className="flex shrink-0 gap-1 overflow-x-auto border-b border-noir-700 px-4 sm:px-6"
      >
        {sections.map(({ id, label }) => (
          <Tab
            key={id}
            disabled={isSaving}
            className="min-h-[44px] border-b-2 border-transparent px-3 text-sm text-pearl-400 outline-none transition-colors hover:text-pearl-100 data-[selected]:border-crimson-500 data-[selected]:text-pearl-50 focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
          >
            {label}
          </Tab>
        ))}
      </TabList>
      <TabPanels className="flex min-h-0 flex-1 flex-col">
        <TabPanel unmount={false} className="flex min-h-0 flex-1 flex-col">
          <form
            id="scene-edit-details"
            onInvalidCapture={() => {
              setSection(0);
              setAdvancedOpen(true);
            }}
            className="flex min-h-0 flex-1 flex-col"
            onSubmit={(event) => {
              event.preventDefault();
              if (!resets.includes('customFields') && dirtyFields.current.has('customFields')) {
                const names = metadata.customFields.map((field) => field.key.trim());
                if (names.some((name) => !name) || new Set(names).size !== names.length) {
                  setAdvancedOpen(true);
                  setValidationError(t`Custom field names must be nonempty and unique.`);
                  return;
                }
              }
              if (dirtyFields.current.has('externalAliases')) {
                const normalized = aliases.map((alias) => ({
                  namespace: alias.namespace.trim(),
                  externalId: alias.externalId.trim(),
                }));
                const identities = normalized.map(
                  (alias) => `${alias.namespace}\u0000${alias.externalId}`
                );
                if (
                  normalized.some(
                    (alias) =>
                      !alias.namespace ||
                      alias.namespace.length > 120 ||
                      !alias.externalId ||
                      alias.externalId.length > 191
                  ) ||
                  new Set(identities).size !== identities.length
                ) {
                  setAdvancedOpen(true);
                  setValidationError(t`External IDs must have a unique namespace and value.`);
                  return;
                }
              }
              setValidationError('');
              onSave({
                title: title.trim(),
                ...(typeOverride ? { contentTypeOverride: typeOverride } : {}),
                ...metadataPatch(metadata, dirtyFields.current, resets),
                ...(dirtyFields.current.has('externalAliases')
                  ? {
                      externalAliases: aliases.map((alias) => ({
                        namespace: alias.namespace.trim(),
                        externalId: alias.externalId.trim(),
                      })),
                    }
                  : {}),
                relationshipIds: selectedIds,
              });
            }}
          >
            <div className={`min-h-0 flex-1 px-4 py-5 sm:px-6 ${isPage ? '' : 'overflow-y-auto'}`}>
              <section aria-labelledby="scene-edit-general">
                <h3 id="scene-edit-general" className="text-sm font-medium text-pearl-200">
                  {t`General`}
                </h3>
                <label className="mt-3 block text-sm text-pearl-400">
                  {t`Title`}
                  <input
                    value={title}
                    onChange={(event) => {
                      dirtyFields.current.add('title');
                      setTitle(event.target.value);
                    }}
                    required
                    disabled={isSaving}
                    maxLength={500}
                    autoFocus={section === 0}
                    className="mt-2 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100 outline-none transition-colors focus:border-crimson-500 focus:ring-1 focus:ring-crimson-500"
                  />
                </label>
                {sceneMetadata?.contentType && (
                  <label className="block text-sm text-pearl-300">
                    {t`Content type`}
                    <select
                      disabled={isSaving}
                      className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
                      value={typeOverride ?? sceneMetadata.contentTypeOverride ?? 'inherit'}
                      onChange={(event) => {
                        dirtyFields.current.add('contentTypeOverride');
                        setTypeOverride(
                          event.target.value as UpdateCanonicalSceneRequest['contentTypeOverride']
                        );
                      }}
                    >
                      <option value="inherit">{t`Use location defaults`}</option>
                      <option value="scene">{t`Scene`}</option>
                      <option value="film">{t`Film`}</option>
                    </select>
                  </label>
                )}
                <fieldset disabled={isSaving}>
                  <SceneMetadataFields
                    {...metadataFieldsProps}
                    fields={['releaseDate', 'studioCode', 'description']}
                  />
                </fieldset>
                {validationError && (
                  <p role="alert" className="mt-3 text-sm text-crimson-300">
                    {validationError}
                  </p>
                )}
              </section>

              <section aria-label={t`Connections`} className="mt-6 space-y-5">
                {(['studio', 'performer', 'tag'] as const)
                  .filter((kind) => visibleKinds.includes(kind))
                  .map(relationshipField)}
              </section>
              <details
                open={advancedOpen}
                onToggle={(event) => setAdvancedOpen(event.currentTarget.open)}
                className="mt-7 border-t border-noir-700 pt-3"
              >
                <summary className="min-h-[44px] cursor-pointer py-3 text-sm font-medium text-pearl-200 focus-visible:ring-2 focus-visible:ring-crimson-400">{t`More details`}</summary>
                <fieldset disabled={isSaving}>
                  <SceneMetadataFields
                    {...metadataFieldsProps}
                    fields={['director', 'urls', 'customFields']}
                  />
                </fieldset>
                {visibleKinds.includes('group') && (
                  <div className="mt-6">{relationshipField('group')}</div>
                )}
                <section
                  className="mt-7 border-t border-noir-700 pt-6"
                  aria-labelledby="scene-edit-external-ids"
                >
                  <div className="flex flex-wrap items-center justify-between gap-3">
                    <div>
                      <h3
                        id="scene-edit-external-ids"
                        className="text-sm font-medium text-pearl-200"
                      >{t`External IDs`}</h3>
                    </div>
                    <button
                      type="button"
                      disabled={isSaving || aliases.length >= 100}
                      onClick={() => {
                        dirtyFields.current.add('externalAliases');
                        setAliases((current) => [...current, { namespace: '', externalId: '' }]);
                      }}
                      className="min-h-[44px] rounded-md border border-noir-600 px-3 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                    >{t`Add external ID`}</button>
                  </div>
                  {aliases.length === 0 ? (
                    <p className="mt-3 text-sm text-pearl-500">{t`No external IDs.`}</p>
                  ) : (
                    <div className="mt-3 space-y-3">
                      {aliases.map((alias, index) => (
                        <div
                          key={index}
                          className="grid gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,2fr)_auto]"
                        >
                          <label className="text-xs text-pearl-400">
                            {t`Namespace`}
                            <input
                              aria-label={t`External ID namespace ${index + 1}`}
                              value={alias.namespace}
                              maxLength={120}
                              disabled={isSaving}
                              onChange={(event) => {
                                dirtyFields.current.add('externalAliases');
                                setAliases((current) =>
                                  current.map((item, itemIndex) =>
                                    itemIndex === index
                                      ? { ...item, namespace: event.target.value }
                                      : item
                                  )
                                );
                              }}
                              className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
                            />
                          </label>
                          <label className="text-xs text-pearl-400">
                            {t`External ID`}
                            <input
                              aria-label={t`External ID value ${index + 1}`}
                              value={alias.externalId}
                              maxLength={191}
                              disabled={isSaving}
                              onChange={(event) => {
                                dirtyFields.current.add('externalAliases');
                                setAliases((current) =>
                                  current.map((item, itemIndex) =>
                                    itemIndex === index
                                      ? { ...item, externalId: event.target.value }
                                      : item
                                  )
                                );
                              }}
                              className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
                            />
                          </label>
                          <button
                            type="button"
                            aria-label={t`Remove external ID ${index + 1}`}
                            disabled={isSaving}
                            onClick={() => {
                              dirtyFields.current.add('externalAliases');
                              setAliases((current) =>
                                current.filter((_, itemIndex) => itemIndex !== index)
                              );
                            }}
                            className="min-h-[44px] self-end px-3 text-sm text-pearl-400 underline hover:text-pearl-100"
                          >{t`Remove`}</button>
                        </div>
                      ))}
                    </div>
                  )}
                </section>
              </details>

              {error && (
                <p role="alert" className="mt-5 text-sm text-crimson-300">
                  {error.message}
                </p>
              )}
            </div>

            {!isPage && (
              // The dialog's footer takes its own room after the scrolling details, so it
              // never sits over them.
              <footer className="flex shrink-0 flex-col-reverse gap-2 border-t border-noir-700 px-4 py-4 sm:flex-row sm:justify-end sm:px-6">
                <button
                  type="button"
                  onClick={onClose}
                  disabled={isSaving}
                  className="min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-300 transition-colors hover:bg-noir-700 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
                >
                  {isDirty ? t`Cancel` : t`Done`}
                </button>
                {isDirty && (
                  <button
                    type="submit"
                    disabled={isSaving || !title.trim()}
                    className="min-h-[44px] rounded-md bg-crimson-600 px-5 text-sm font-medium text-pearl-50 transition-colors hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-300 disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    {isSaving ? t`Saving…` : t`Save changes`}
                  </button>
                )}
              </footer>
            )}
          </form>
        </TabPanel>
        {mediaDetails && (
          <TabPanel unmount={false} className="min-h-0 flex-1 overflow-y-auto px-4 py-5 sm:px-6">
            {mediaDetails}
          </TabPanel>
        )}
        {generation && (
          <TabPanel unmount={false} className="min-h-0 flex-1 overflow-y-auto px-4 py-5 sm:px-6">
            {generation}
          </TabPanel>
        )}
        {maintenance && (
          <TabPanel unmount={false} className="min-h-0 flex-1 overflow-y-auto px-4 py-3 sm:px-6">
            {maintenance}
          </TabPanel>
        )}
        {artwork && (
          <TabPanel unmount={false} className="min-h-0 flex-1 px-4 py-5 sm:px-6">
            {artwork}
          </TabPanel>
        )}
        {subtitles && (
          <TabPanel unmount={false} className="min-h-0 flex-1 overflow-y-auto px-4 py-5 sm:px-6">
            {subtitles}
          </TabPanel>
        )}
      </TabPanels>
    </TabGroup>
  );
  if (!isOpen) return null;
  const pageActions: EditorPageActionsProps = {
    formId: 'scene-edit-details',
    dirty: isDirty,
    saving: isSaving,
    canSave: Boolean(title.trim()),
    onClose,
    onSave: () => setSection(0),
  };
  if (isPage)
    return (
      <article aria-label={editorTitle} className="mx-auto w-full max-w-6xl px-4 py-4 sm:px-6">
        <button
          type="button"
          onClick={onClose}
          disabled={isSaving}
          className="mb-2 min-h-[44px] text-sm text-pearl-300 underline-offset-4 hover:underline focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
        >
          {isFilm ? t`Back to film` : t`Back to scene`}
        </button>
        <header className="mb-3 flex flex-wrap items-center justify-between gap-x-4 gap-y-3">
          <div className="flex min-w-0 items-center gap-4">
            {poster && (
              <PolicyImage
                allowed
                src={poster}
                alt=""
                className={
                  isFilm
                    ? 'h-24 w-auto max-w-40 shrink-0 rounded object-contain'
                    : 'h-16 w-28 shrink-0 rounded object-cover'
                }
              />
            )}
            <div className="min-w-0">
              <h1 className="text-2xl font-semibold text-pearl-50">{editorTitle}</h1>
              <p className="mt-1 break-words text-sm text-pearl-300">{sceneTitle}</p>
            </div>
          </div>
          <div ref={setHeaderActions} className="ms-auto">
            <EditorPageActions {...pageActions} />
          </div>
        </header>
        {editor}
        <UnsavedChangesBar {...pageActions} headerActions={headerActions} />
      </article>
    );
  return (
    <ModalDialogShell
      isOpen={isOpen}
      title={editorTitle}
      subtitle={sceneTitle}
      closeLabel={isFilm ? t`Close film editor` : t`Close scene editor`}
      closeDisabled={isSaving}
      maxWidthClass="max-w-4xl"
      onClose={onClose}
    >
      {editor}
    </ModalDialogShell>
  );
};

export default SceneEditDialog;
