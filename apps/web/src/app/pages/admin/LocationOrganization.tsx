import React, { useState } from 'react';
import { useQueries, useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import { useDebouncedValue } from '../../../hooks/useDebouncedValue';
import { catalogEntityQuery } from '../../../platform/admin/catalogEntitiesQueries';
import {
  metadataProvidersQuery,
  requiresFilmForScene,
} from '../../../platform/admin/metadataQueries';
import type {
  LibrarySourceContentType,
  SourceOrganization,
  SourceFolderRule,
} from '../../../platform/admin/librarySourcesApi';
import { sourceTagChoicesQuery } from '../../../platform/admin/librarySourcesQueries';
import { LocationTypeSelect } from './LocationTypeReview';

const input =
  'min-h-[44px] min-w-0 rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400';
const action =
  'min-h-[44px] text-pearl-200 underline underline-offset-4 hover:text-pearl-50 disabled:opacity-50';

type Props = {
  libraryId: string;
  contentType: LibrarySourceContentType;
  value?: SourceOrganization;
  onChange: (value: SourceOrganization) => void;
};

function ScannerDefaults({ libraryId, contentType, value = {}, onChange }: Props) {
  const [term, setTerm] = useState('');
  const search = useDebouncedValue(term.trim(), 250);
  const choices = useQuery(sourceTagChoicesQuery(libraryId, search));
  const providers = useQuery(metadataProvidersQuery(libraryId));
  const supportsFilms =
    contentType === 'film' || value.folderRules?.some((rule) => rule.contentType === 'film');
  const providerOptions =
    providers.data?.filter(
      (provider) => provider.sceneDiscovery && (supportsFilms || !requiresFilmForScene(provider))
    ) ?? [];
  const ids = value.defaultTagIds ?? [];
  const picked = useQueries({ queries: ids.map((id) => catalogEntityQuery(libraryId, id)) });
  const setTags = (defaultTagIds: string[]) => onChange({ ...value, defaultTagIds });
  return (
    <>
      <p className="text-xs text-pearl-400">{t`Tags and provider preferences apply to newly scanned titles. Existing tags stay in place.`}</p>
      <label className="flex flex-col gap-1">
        <span>{t`Preferred discovery provider`}</span>
        <select
          className={input}
          value={value.preferredProviderId ?? ''}
          onChange={(event) =>
            onChange({ ...value, preferredProviderId: event.target.value || undefined })
          }
        >
          <option value="">{t`Library defaults`}</option>
          {value.preferredProviderId &&
            !providerOptions.some((p) => p.id === value.preferredProviderId) && (
              <option value={value.preferredProviderId}>
                {providers.isPending ? t`Loading provider…` : t`Unavailable provider`}
              </option>
            )}
          {providerOptions.map((provider) => (
            <option key={provider.id} value={provider.id}>
              {provider.name}
              {!provider.enabled || !provider.outboundEnabled ? t` (inactive)` : ''}
            </option>
          ))}
        </select>
      </label>
      {providers.isError && <p role="alert">{t`Providers could not be loaded.`}</p>}
      <p className="text-xs text-pearl-400">{t`Only the selected provider searches new titles when active. Otherwise Velvet uses the library defaults.`}</p>
      <label className="flex flex-col gap-1">
        <span>{t`Default tags`}</span>
        <input
          className={input}
          value={term}
          onChange={(event) => setTerm(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === 'Enter') event.preventDefault();
          }}
          placeholder={t`Find a library tag`}
          autoComplete="off"
          disabled={ids.length >= 32}
        />
      </label>
      {ids.length > 0 && (
        <ul className="flex flex-wrap gap-2">
          {ids.map((id, i) => {
            const name =
              picked[i].data?.entity.name ??
              (picked[i].isPending ? t`Loading tag…` : t`Unavailable tag`);
            return (
              <li key={id}>
                <button
                  type="button"
                  className={action}
                  aria-label={t`Remove ${name}`}
                  onClick={() => setTags(ids.filter((tag) => tag !== id))}
                >
                  {name} ×
                </button>
              </li>
            );
          })}
        </ul>
      )}
      {search && search === term.trim() && ids.length < 32 && (
        <div className="max-h-44 overflow-y-auto">
          {choices.isError && <p role="alert">{t`Tags could not be loaded.`}</p>}
          {choices.isPending && <p role="status">{t`Finding tags…`}</p>}
          {choices.data?.items.length === 0 && <p>{t`No matching tags.`}</p>}
          {choices.data?.items.map((tag) => (
            <button
              type="button"
              key={tag.id}
              className="block min-h-[44px] w-full px-2 text-left hover:bg-noir-800 disabled:opacity-50"
              disabled={ids.includes(tag.id)}
              onClick={() => {
                setTags([...ids, tag.id]);
                setTerm('');
              }}
            >
              {tag.name}
            </button>
          ))}
        </div>
      )}
    </>
  );
}

export default function LocationOrganization(props: Props) {
  const [open, setOpen] = useState(false);
  const rules = props.value?.folderRules ?? [];
  const setRules = (folderRules: SourceFolderRule[]) =>
    props.onChange({ ...props.value, folderRules });
  const replace = (index: number, change: Partial<SourceFolderRule>) =>
    setRules(rules.map((rule, i) => (i === index ? { ...rule, ...change } : rule)));
  return (
    <details
      className="min-w-0 basis-full space-y-3 text-sm text-pearl-300 sm:col-span-2"
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary className="min-h-[44px] cursor-pointer py-3">{t`Folder rules, tags and metadata`}</summary>
      <p className="text-xs text-pearl-400">{t`Enter a folder relative to this location, such as Archive/Films. The most specific matching folder sets the type for existing and new titles. Manual title overrides take priority.`}</p>
      {rules.map(({ folder, contentType }, index) => {
        const n = index + 1;
        return (
          <div key={index} className="flex flex-wrap items-center gap-2">
            <input
              className={input + ' flex-1'}
              aria-label={t`Relative folder ${n}`}
              required
              value={folder}
              maxLength={1024}
              placeholder="Archive/Films"
              onChange={(event) => replace(index, { folder: event.target.value })}
            />
            <LocationTypeSelect
              label={t`Folder type ${n}`}
              value={contentType}
              onChange={(type) => replace(index, { contentType: type })}
            />
            <button
              type="button"
              className={action}
              aria-label={t`Remove folder rule ${n}`}
              onClick={() => setRules(rules.filter((_, i) => i !== index))}
            >{t`Remove`}</button>
          </div>
        );
      })}
      <button
        type="button"
        disabled={rules.length >= 64}
        className={action}
        onClick={() => setRules([...rules, { folder: '', contentType: 'scene' }])}
      >{t`Add folder rule`}</button>
      {open && <ScannerDefaults {...props} />}
    </details>
  );
}
