import ReleaseFollowButton from '../../components/ReleaseFollowButton';
import { selectProfileClaims } from '../../utils/metadataClaims';
import React, { useCallback, useEffect, useId, useState } from 'react';
import EntityProfileLoading from '../../components/EntityProfileLoading';
import BackLink from '../../components/BackLink';
import { useBackOriginTitle } from '../../platform/router/backOriginTitles';
import { Link, useNavigate, useParams, useSearch } from '@tanstack/react-router';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import { Menu, MenuButton, MenuItem, MenuItems } from '@headlessui/react';
import { plural, t } from '@lingui/core/macro';
import { useLingui } from '@lingui/react';
import {
  BookmarkIcon,
  EllipsisHorizontalIcon,
  PencilSquareIcon,
  PhotoIcon,
} from '@heroicons/react/24/outline';

import { getFormattingLocale } from '../../i18n/formattingLocale';
import {
  getCatalogEntity,
  getCatalogEntityById,
  resolveCatalogEntityAlias,
  type CatalogEntityKind,
} from '../../platform/admin/catalogEntitiesApi';
import {
  forcePerformerFingerprints,
  forcePerformerMetadataRefresh,
  forceStudioFingerprints,
  forceStudioMetadataRefresh,
} from '../../platform/admin/metadataApi';
import {
  listEntitySceneViews,
  type EntityScenePage,
} from '../../platform/velvet/catalogViewModels';
import { listCatalogGalleries } from '../../platform/velvet/imageGallerySdk';
import CanonicalSceneCard from '../../components/CanonicalSceneCard';
import VirtualSceneGrid from '../../components/VirtualSceneGrid';

import PolicyImage from '../../components/PolicyImage';
import StudioLogo from '../../components/StudioLogo';
import StudioArtwork from '../../components/StudioArtwork';
import { studioFingerprintMessage } from '../../components/studioFingerprintMessage';
import { saveCanonicalContinuation } from '../../modules/playback/continuationStore';
import {
  readScenePage,
  scenePageWindowOptions,
  sceneWindowOffset,
} from '../../modules/browse/scenePageWindow';
import { useScopedClientPolicy } from '../context/ClientPolicyProvider';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { hasAdminAccess } from '../../platform/admin/access';
import { queryKeys } from '../../platform/query/keys';
import { useIsMobile } from '../../hooks/useMediaQuery';
import { useCollectionsAvailability } from '../context/CollectionsProvider';
import { useFavorites } from '../../hooks/useFavorites';
import { useSentExclusions } from '../../hooks/useSentExclusions';
import type { SentExclusions } from '../../platform/settings/entityExclusions';
import { useSettings } from '../context/SettingsProvider';
import { canonicalVideoFilter } from '../../utils/canonicalVideoFilter';
import { librariesQueryOptions, resolveLibraryId } from '../../platform/velvet/librarySelection';

const PerformerRecommendations = React.lazy(
  () => import('../../components/PerformerRecommendations')
);

const PerformerGalleryCards = React.lazy(() => import('../../components/PerformerGalleryCards'));

interface CanonicalEntityDetailProps {
  kind: Extract<CatalogEntityKind, 'performer' | 'studio'>;
}

const titleCaseProviderValue = (value: string): string =>
  value
    .toLocaleLowerCase()
    .split('_')
    .map((part) => (part ? part[0].toLocaleUpperCase() + part.slice(1) : part))
    .join(' ');

const formatProfileValue = (value: unknown): string => {
  if (typeof value === 'number') return String(value);
  if (typeof value === 'string')
    return /^[A-Z_]+$/.test(value) ? titleCaseProviderValue(value) : value;
  if (!Array.isArray(value)) return '';
  return value
    .map((item) => {
      if (typeof item === 'string') return item;
      if (!item || typeof item !== 'object') return '';
      const record = item as Record<string, unknown>;
      const location = typeof record.location === 'string' ? record.location : '';
      const description = typeof record.description === 'string' ? record.description : '';
      return [location, description].filter(Boolean).join(' — ');
    })
    .filter(Boolean)
    .join(', ');
};

const extractLinks = (value: unknown): Array<{ href: string; label: string }> => {
  const candidates = Array.isArray(value) ? value : [value];
  const seen = new Set<string>();
  return candidates.flatMap((item) => {
    const candidate =
      typeof item === 'string'
        ? item
        : item &&
            typeof item === 'object' &&
            typeof (item as Record<string, unknown>).url === 'string'
          ? ((item as Record<string, unknown>).url as string)
          : '';
    if (!candidate || seen.has(candidate)) return [];
    try {
      const url = new URL(candidate);
      if (!['http:', 'https:'].includes(url.protocol)) return [];
      seen.add(candidate);
      const hostname = url.hostname.replace(/^www\./, '');
      const knownLabels: Record<string, string> = {
        'stashdb.org': 'StashDB',
        'theporndb.net': 'ThePornDB',
        'babepedia.com': 'BabePedia',
        'boobpedia.com': 'Boobpedia',
        'instagram.com': 'Instagram',
        'twitter.com': 'X / Twitter',
        'x.com': 'X / Twitter',
        'iafd.com': 'IAFD',
        'imdb.com': 'IMDb',
        'themoviedb.org': 'TMDB',
      };
      return [{ href: url.toString(), label: knownLabels[hostname] ?? hostname }];
    } catch {
      return [];
    }
  });
};

/** A YYYY-MM-DD claim as a UTC calendar day, or null when it is not a real date. */
const parseCalendarDate = (value: string): number | null => {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
  if (!match) return null;
  const [year, month, day] = match.slice(1).map(Number);
  const time = Date.UTC(year, month - 1, day);
  const date = new Date(time);
  return date.getUTCFullYear() === year &&
    date.getUTCMonth() === month - 1 &&
    date.getUTCDate() === day
    ? time
    : null;
};

const calculateAge = (birthDate: string, deathDate = ''): number | null => {
  if (
    !/^\d{4}-\d{2}-\d{2}$/.test(birthDate) ||
    (deathDate && !/^\d{4}-\d{2}-\d{2}$/.test(deathDate)) ||
    parseCalendarDate(birthDate) === null ||
    (deathDate && parseCalendarDate(deathDate) === null)
  )
    return null;
  const birth = new Date(`${birthDate}T00:00:00Z`);
  const end = deathDate ? new Date(`${deathDate}T00:00:00Z`) : new Date();
  if (Number.isNaN(birth.getTime()) || Number.isNaN(end.getTime())) return null;
  let age = end.getUTCFullYear() - birth.getUTCFullYear();
  if (
    end.getUTCMonth() < birth.getUTCMonth() ||
    (end.getUTCMonth() === birth.getUTCMonth() && end.getUTCDate() < birth.getUTCDate())
  ) {
    age -= 1;
  }
  return age >= 0 ? age : null;
};

/** Formats a date-only claim without a timezone day shift; other values stay as provided. */
const formatCalendarDate = (value: string, locale: string): string => {
  const time = parseCalendarDate(value);
  if (time === null) return value;
  try {
    return new Intl.DateTimeFormat(getFormattingLocale(locale), {
      year: 'numeric',
      month: 'long',
      day: 'numeric',
      timeZone: 'UTC',
    }).format(time);
  } catch {
    return value;
  }
};

const canonicalIdPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;

function useRelatedTitles(
  libraryId: string,
  kind: 'studio' | 'performer',
  sceneEntityID: string | undefined,
  video: 'vr' | 'flat' | undefined,
  contentType: 'scene' | 'film',
  blocks: SentExclusions,
  clips = false
) {
  return useInfiniteQuery({
    queryKey: queryKeys.entityScenes(
      libraryId,
      kind,
      sceneEntityID,
      clips ? 'clips' : (video ?? 'all'),
      contentType,
      blocks
    ),
    queryFn: ({ pageParam, signal }) =>
      readScenePage(
        pageParam,
        (cursor) =>
          listEntitySceneViews(
            libraryId,
            kind,
            sceneEntityID!,
            cursor,
            signal,
            40,
            video,
            contentType,
            clips ? 'portrait' : undefined,
            blocks
          ),
        (page) => page.scenes.length
      ),
    ...scenePageWindowOptions<EntityScenePage>((page) => page.scenes.length),
    enabled: Boolean(libraryId && sceneEntityID),
  });
}

const CanonicalEntityDetail: React.FC<CanonicalEntityDetailProps> = ({ kind }) => {
  const { i18n } = useLingui();
  const { id = '' } = useParams({ strict: false });
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const search = useSearch({ strict: false }) as Record<string, unknown>;
  const { user } = useSessionAuth();
  const isAdmin = hasAdminAccess(user);
  const { available: collectionsAvailable } = useCollectionsAvailability();
  const favorites = useFavorites();
  const [bookmarkError, setBookmarkError] = useState('');
  const isMobile = useIsMobile();
  const performerProfile = kind === 'performer';
  const mobileStudio = isMobile && kind === 'studio';
  const profileTabsId = useId();
  const requestedSection = (
    ['scenes', 'films', 'galleries', 'recommended', 'studios', 'about'] as const
  ).find(
    (section) =>
      section === search.tab &&
      (kind === 'studio' ? section !== 'recommended' : section !== 'studios' && section !== 'about')
  );
  const [performerAbout, setPerformerAbout] = useState<{
    identity: string;
    expanded: boolean;
  } | null>(null);
  const [studioAction, setStudioAction] = useState<'idle' | 'running' | 'done' | 'error'>('idle');
  const [studioActionNotice, setStudioActionNotice] = useState('');
  const requestedLibrary = typeof search.library === 'string' ? search.library : '';
  const canonicalIdentity = canonicalIdPattern.test(id);
  const librariesQuery = useQuery({ ...librariesQueryOptions(), enabled: !canonicalIdentity });
  const legacyLibraryId = resolveLibraryId(librariesQuery.data, requestedLibrary);
  const { vrFilter, excludedEntities } = useSettings();
  const blocks = useSentExclusions();
  const video = canonicalVideoFilter(vrFilter);
  const identityQuery = useQuery({
    queryKey: queryKeys.catalogEntityAlias(canonicalIdentity ? '' : legacyLibraryId, id),
    queryFn: ({ signal }) => resolveCatalogEntityAlias(legacyLibraryId, 'stash', id, signal),
    enabled: Boolean(id && !canonicalIdentity && legacyLibraryId),
  });
  const resolvedID = canonicalIdentity ? id : identityQuery.data;
  const entityQuery = useQuery({
    queryKey: canonicalIdentity
      ? queryKeys.catalogEntityById(resolvedID)
      : queryKeys.catalogEntity(legacyLibraryId, resolvedID),
    queryFn: ({ signal }) =>
      canonicalIdentity
        ? getCatalogEntityById(resolvedID!, signal)
        : getCatalogEntity(legacyLibraryId, resolvedID!, signal),
    enabled: Boolean(resolvedID && (canonicalIdentity || legacyLibraryId)),
  });
  const libraryId =
    entityQuery.data?.entity.libraryId ?? (canonicalIdentity ? '' : legacyLibraryId);
  const clientPolicy = useScopedClientPolicy(libraryId);
  const canonicalID = entityQuery.data?.entity.id;
  const sceneEntityID = canonicalID ?? resolvedID;
  useEffect(() => {
    if (canonicalID && (canonicalID !== id || 'library' in search)) {
      queryClient.setQueryData(queryKeys.catalogEntityById(canonicalID), entityQuery.data);
      void navigate({
        to: kind === 'studio' ? '/studio/$id' : '/performer/$id',
        params: { id: canonicalID },
        search: { ...search, library: undefined },
        replace: true,
      });
    }
  }, [canonicalID, entityQuery.data, id, kind, navigate, queryClient, search]);
  const scenePage = useRelatedTitles(
    libraryId,
    kind,
    sceneEntityID,
    video,
    'scene',
    blocks,
    vrFilter === 'clips'
  );
  const filmPage = useRelatedTitles(
    libraryId,
    kind,
    sceneEntityID,
    vrFilter === 'clips' ? undefined : video,
    'film',
    blocks
  );
  const sceneCount = scenePage.data?.pages[0]?.total;
  const filmCount = filmPage.data?.pages[0]?.total;
  const showFilms = filmCount !== 0;
  const showScenes = sceneCount !== 0 || filmCount === 0;
  const filmSelected = showFilms && (requestedSection === 'films' || !showScenes);
  const scenesQuery = filmSelected ? filmPage : scenePage;
  const { fetchNextPage: fetchNextScenes, fetchPreviousPage: fetchPreviousScenes } = scenesQuery;
  // A page read never cancels a refetch already running; it waits for it instead.
  const loadNextScenes = useCallback(
    () => fetchNextScenes({ cancelRefetch: false }),
    [fetchNextScenes]
  );
  const loadPreviousScenes = useCallback(
    () => fetchPreviousScenes({ cancelRefetch: false }),
    [fetchPreviousScenes]
  );
  const galleriesQuery = useInfiniteQuery({
    queryKey: queryKeys.entityGalleryList(libraryId, sceneEntityID, blocks),
    queryFn: ({ pageParam, signal }) =>
      listCatalogGalleries(libraryId, pageParam, signal, sceneEntityID!, blocks),
    initialPageParam: null as string | null,
    getNextPageParam: (lastPage) => lastPage.nextCursor ?? undefined,
    enabled: Boolean(
      libraryId &&
      sceneEntityID &&
      clientPolicy.galleriesAllowed &&
      (kind === 'performer' || kind === 'studio' || requestedSection === 'galleries')
    ),
  });

  // The next page's back link names this one.
  useBackOriginTitle(
    entityQuery.data?.entity.kind === kind ? entityQuery.data.entity.name : undefined
  );

  if (
    (!canonicalIdentity && librariesQuery.isLoading) ||
    identityQuery.isLoading ||
    entityQuery.isLoading
  ) {
    return <EntityProfileLoading kind={kind} />;
  }
  if (
    (!canonicalIdentity && librariesQuery.isError) ||
    identityQuery.isError ||
    entityQuery.isError ||
    !entityQuery.data
  ) {
    return (
      <div role="alert" className="px-4 py-12 text-center text-sm text-crimson-300">
        {t`This catalog identity could not be loaded.`}
      </div>
    );
  }

  const graph = entityQuery.data;
  if (graph.entity.kind !== kind) {
    return (
      <div role="alert" className="px-4 py-12 text-center text-sm text-crimson-300">
        {t`This catalog identity has a different type.`}
      </div>
    );
  }

  const galleries = galleriesQuery.data?.pages.flatMap((page) => page.items) ?? [];
  const youBlockedThis = excludedEntities[kind === 'studio' ? 'studios' : 'performers'].some(
    ({ id }) => id === graph.entity.id
  );
  const subStudios = graph.children.filter(
    (studio) => !blocks.excludeStudioId?.includes(studio.id)
  );
  const subStudioCount = graph.childCount - (graph.children.length - subStudios.length);

  const profileClaims = selectProfileClaims(graph.metadataClaims);
  const claimValue = (field: string) => profileClaims.get(field)?.value;
  const aliases = formatProfileValue(claimValue('aliases'));
  const links = extractLinks(claimValue('urls'));
  if (kind === 'performer') {
    for (const { namespace, externalId } of graph.externalAliases) {
      if (namespace !== 'plugin-tmdb:person' || !/^[1-9]\d*$/.test(externalId)) continue;
      const linked = links.some(
        (link) =>
          link.label === 'TMDB' &&
          /^\/person\/([1-9]\d*)(?:-[^/]+)?\/?$/.exec(new URL(link.href).pathname)?.[1] ===
            externalId
      );
      if (!linked) {
        links.push({ href: `https://www.themoviedb.org/person/${externalId}`, label: 'TMDB' });
      }
    }
  }
  const birthDate = formatProfileValue(claimValue('birth_date'));
  const deathDate = formatProfileValue(claimValue('death_date'));
  const age = birthDate ? calculateAge(birthDate, deathDate) : null;
  const birthDateLabel = birthDate ? formatCalendarDate(birthDate, i18n.locale) : '';
  const birthDateWithAge =
    birthDateLabel && age != null
      ? `${birthDateLabel} · ${plural(age, { one: 'age #', other: 'age #' })}`
      : birthDateLabel;
  const gender = formatProfileValue(claimValue('gender'));
  const measurements = [
    [formatProfileValue(claimValue('band_size')), formatProfileValue(claimValue('cup_size'))].join(
      ''
    ),
    formatProfileValue(claimValue('waist_size')),
    formatProfileValue(claimValue('hip_size')),
  ]
    .filter(Boolean)
    .join('–');
  const career = [
    formatProfileValue(claimValue('career_start_year')),
    formatProfileValue(claimValue('career_end_year')),
  ]
    .filter(Boolean)
    .join('–');
  const rawCountry = formatProfileValue(claimValue('country'));
  let country = rawCountry;
  if (/^[a-z]{2}$/i.test(rawCountry)) {
    try {
      country =
        new Intl.DisplayNames([getFormattingLocale()], { type: 'region' }).of(
          rawCountry.toUpperCase()
        ) ?? rawCountry.toUpperCase();
    } catch {
      country = rawCountry.toUpperCase();
    }
  }
  const headerProfileEntries = performerProfile
    ? [
        {
          field: 'birth_date',
          label: t`Born`,
          value: birthDateWithAge,
        },
        { field: 'country', label: t`Country`, value: country },
        {
          field: 'height_cm',
          label: t`Height`,
          value: claimValue('height_cm') ? `${formatProfileValue(claimValue('height_cm'))} cm` : '',
        },
        {
          field: 'career_start_year',
          label: t`Career start`,
          value: formatProfileValue(claimValue('career_start_year')),
        },
      ].filter((entry) => Boolean(entry.value))
    : [];
  const profileEntries =
    kind === 'performer'
      ? [
          {
            field: 'birth_date',
            label: t`Born:`,
            value: performerProfile ? birthDateWithAge : birthDateLabel,
          },
          ...(performerProfile ? [{ field: 'gender', label: t`Gender`, value: gender }] : []),
          {
            field: 'country',
            label: t`Country`,
            value: country,
          },
          {
            field: 'ethnicity',
            label: t`Ethnicity`,
            value: formatProfileValue(claimValue('ethnicity')),
          },
          {
            field: 'eye_color',
            label: t`Eye Color`,
            value: formatProfileValue(claimValue('eye_color')),
          },
          {
            field: 'hair_color',
            label: t`Hair Color`,
            value: formatProfileValue(claimValue('hair_color')),
          },
          {
            field: 'height_cm',
            label: t`Height`,
            value: claimValue('height_cm')
              ? `${formatProfileValue(claimValue('height_cm'))} cm`
              : '',
          },
          { field: 'measurements', label: t`Measurements`, value: measurements },
          { field: 'career', label: t`Career Length`, value: career },
          {
            field: 'tattoos',
            label: t`Tattoos`,
            value: formatProfileValue(claimValue('tattoos')),
          },
          {
            field: 'piercings',
            label: t`Piercings`,
            value: formatProfileValue(claimValue('piercings')),
          },
        ].filter(
          (entry) =>
            Boolean(entry.value) &&
            !headerProfileEntries.some((summary) => summary.field === entry.field)
        )
      : [];
  const narrativeProfileFields = new Set(['tattoos', 'piercings']);
  const compactProfileEntries = profileEntries.filter(
    (entry) => !narrativeProfileFields.has(entry.field)
  );
  const narrativeProfileEntries = profileEntries.filter((entry) =>
    narrativeProfileFields.has(entry.field)
  );
  const scenes = scenesQuery.data?.pages.flatMap((page) => page.scenes) ?? [];
  const sceneTotal = sceneCount ?? 0;
  const filmTotal = filmCount ?? 0;
  const titleTotal = sceneTotal + filmTotal;
  const titleCounts = (
    <>
      {sceneTotal > 0 && <span>{plural(sceneTotal, { one: '# scene', other: '# scenes' })}</span>}
      {filmTotal > 0 && <span>{plural(filmTotal, { one: '# film', other: '# films' })}</span>}
    </>
  );
  const saved =
    kind === 'performer'
      ? favorites.isPerformerFavorited(graph.entity.id)
      : favorites.isStudioFavorited(graph.entity.id);
  const toggleFavorite = async () => {
    if (kind === 'performer') {
      if (saved) await favorites.removePerformerFavorite(graph.entity.id);
      else
        await favorites.addPerformerFavorite({
          id: graph.entity.id,
          name: graph.entity.name,
          image_path: graph.entity.artworkUrl,
        });
    } else {
      if (saved) await favorites.removeStudioFavorite(graph.entity.id);
      else
        await favorites.addStudioFavorite({
          id: graph.entity.id,
          name: graph.entity.name,
          image_path: graph.entity.artworkUrl,
        });
    }
  };
  const editLabel = `${t`Edit`} ${kind === 'performer' ? t`Performer` : t`Studio`}`;
  const profileIdentity = `${libraryId}:${graph.entity.id}`;
  const defaultSection = !showScenes
    ? 'films'
    : kind === 'studio' && titleTotal === 0 && !scenesQuery.isPending && subStudios.length > 0
      ? 'studios'
      : performerProfile && titleTotal === 0 && !scenesQuery.isPending && galleries.length > 0
        ? 'galleries'
        : 'scenes';
  const selectedSection = requestedSection ?? defaultSection;
  const selectProfileSection = (
    section: 'scenes' | 'films' | 'galleries' | 'recommended' | 'studios' | 'about'
  ) => {
    void navigate({
      to: kind === 'studio' ? '/studio/$id' : '/performer/$id',
      params: { id: graph.entity.id },
      search: {
        ...search,
        tab: section === 'scenes' && defaultSection === 'scenes' ? undefined : section,
        source: section === 'galleries' ? search.source : undefined,
      },
      replace: true,
      resetScroll: false,
    });
  };
  // A performer's or studio's Galleries tab shows only while it has galleries: a provider's
  // portraits and logos are artwork, never a gallery.
  const showGalleries =
    galleries.length > 0 ||
    galleriesQuery.isError ||
    (requestedSection === 'galleries' && galleriesQuery.isPending);
  const activeSection =
    (selectedSection === 'films' && !showFilms) ||
    (selectedSection === 'scenes' && !showScenes) ||
    (selectedSection === 'galleries' && (!clientPolicy.galleriesAllowed || !showGalleries)) ||
    (selectedSection === 'studios' && subStudios.length === 0) ||
    (selectedSection === 'recommended' && youBlockedThis)
      ? defaultSection
      : selectedSection;
  const aboutExpanded = performerProfile
    ? performerAbout?.identity === profileIdentity
      ? performerAbout.expanded
      : titleTotal === 0 &&
        galleries.length === 0 &&
        !scenesQuery.isPending &&
        !galleriesQuery.isPending
    : activeSection === 'about';
  const profileTabs =
    kind === 'studio'
      ? [
          ...(showScenes ? [{ section: 'scenes' as const, label: t`Scenes` }] : []),
          ...(showFilms ? [{ section: 'films' as const, label: t`Films` }] : []),
          ...(clientPolicy.galleriesAllowed && showGalleries
            ? [{ section: 'galleries' as const, label: t`Galleries` }]
            : []),
          ...(subStudios.length > 0
            ? [{ section: 'studios' as const, label: t`Sub-Studios` }]
            : []),
        ]
      : [
          ...(showScenes ? [{ section: 'scenes' as const, label: t`Scenes` }] : []),
          ...(showFilms ? [{ section: 'films' as const, label: t`Films` }] : []),
          ...(clientPolicy.galleriesAllowed && showGalleries
            ? [{ section: 'galleries' as const, label: t`Galleries` }]
            : []),
          // Nothing is recommended for a performer the viewer blocked.
          ...(youBlockedThis ? [] : [{ section: 'recommended' as const, label: t`Recommended` }]),
        ];
  // A single section is not a choice: no tab bar, and its heading labels its panel. With tabs,
  // each tab shows its count and labels its panel; the panel's heading stays for screen
  // readers' heading navigation but is not shown twice.
  const sectionTabs = profileTabs.length > 1;
  const sectionHeadingClass = sectionTabs
    ? 'sr-only'
    : 'scroll-mt-6 text-xl font-semibold text-pearl-100';
  const sectionCount = (section: (typeof profileTabs)[number]['section']): number | null =>
    section === 'films'
      ? (filmCount ?? null)
      : section === 'scenes'
        ? (sceneCount ?? null)
        : section === 'galleries'
          ? (galleriesQuery.data?.pages[0]?.total ?? 0)
          : section === 'studios'
            ? subStudios.length
            : null;

  const sectionNavigation = sectionTabs ? (
    <div
      role="tablist"
      aria-label={kind === 'studio' ? t`Studio sections` : t`Performer sections`}
      className={`flex overflow-x-auto border-b border-noir-700 ${performerProfile ? 'mt-5' : 'mt-6'}`}
    >
      {profileTabs.map(({ section, label }, index) => (
        <button
          key={section}
          id={`${profileTabsId}-${section}-tab`}
          type="button"
          role="tab"
          aria-selected={activeSection === section}
          aria-controls={`${profileTabsId}-${section}-panel`}
          tabIndex={
            activeSection === section || (activeSection === 'about' && index === 0) ? 0 : -1
          }
          onClick={() => selectProfileSection(section)}
          onKeyDown={(event) => {
            let nextIndex: number;
            if (event.key === 'Home') nextIndex = 0;
            else if (event.key === 'End') nextIndex = profileTabs.length - 1;
            else if (event.key === 'ArrowRight' || event.key === 'ArrowLeft') {
              const rtl = getComputedStyle(event.currentTarget).direction === 'rtl';
              const step = (event.key === 'ArrowRight') !== rtl ? 1 : -1;
              nextIndex = (index + step + profileTabs.length) % profileTabs.length;
            } else {
              return;
            }
            event.preventDefault();
            const nextSection = profileTabs[nextIndex].section;
            selectProfileSection(nextSection);
            document.getElementById(`${profileTabsId}-${nextSection}-tab`)?.focus();
          }}
          className={`min-h-[44px] border-b-2 flex-1 sm:flex-none ${performerProfile ? 'px-2 sm:px-5' : 'px-4 sm:px-6'} text-sm font-medium outline-none transition-colors focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400 ${activeSection === section ? 'border-crimson-400 bg-noir-800 text-pearl-50' : 'border-transparent text-pearl-400 hover:text-pearl-100'}`}
        >
          {label}
          {sectionCount(section) !== null && (
            <span aria-hidden="true" className="ms-2 text-xs font-normal text-pearl-500">
              {sectionCount(section)}
            </span>
          )}
        </button>
      ))}
    </div>
  ) : null;

  return (
    <article className="mx-auto min-h-full max-w-7xl px-4 py-6 sm:px-6 lg:px-8">
      <BackLink
        fallbackTo={kind === 'performer' ? '/performers' : '/studios'}
        fallbackLibrary={libraryId}
        fallbackLabel={kind === 'performer' ? t`Back to performers` : t`Back to studios`}
        className="inline-flex min-h-[44px] items-center gap-2 text-sm text-pearl-500 transition-colors hover:text-pearl-200"
      />

      <header className="relative z-30 mt-2 rounded-lg border border-noir-700 bg-noir-900">
        <div
          className={`grid grid-cols-[84px_minmax(0,1fr)] gap-3 p-4 ${kind === 'studio' ? 'md:grid-cols-[220px_1fr] md:gap-0 md:p-0' : 'md:grid-cols-[144px_minmax(0,1fr)] md:gap-x-6 md:p-6'}`}
        >
          <div
            className={`overflow-hidden bg-noir-850 ${kind === 'performer' ? `h-28 w-[84px] rounded-lg md:w-36 ${headerProfileEntries.length ? 'md:row-span-2 md:h-full md:min-h-48' : 'md:h-48'}` : 'flex h-[84px] w-[84px] items-center justify-center rounded-xl p-3 md:h-auto md:w-full md:rounded-s-lg md:rounded-e-none md:p-5'}`}
          >
            {graph.entity.artworkState === 'ready' && graph.entity.artworkUrl ? (
              kind === 'studio' ? (
                <StudioLogo
                  src={graph.entity.artworkUrl}
                  tone={graph.entity.artworkTone}
                  allowed={clientPolicy.imagesAllowed}
                  alt={t`${graph.entity.name} cover`}
                  className="h-full w-full object-contain"
                />
              ) : (
                <PolicyImage
                  src={graph.entity.artworkUrl}
                  allowed={clientPolicy.imagesAllowed}
                  alt={t`${graph.entity.name} cover`}
                  className="h-full w-full object-cover object-top md:object-center"
                />
              )
            ) : kind === 'studio' && graph.entity.markUrl ? (
              // The header keeps the wide logo; a studio with only a mark shows
              // it letterboxed.
              <StudioArtwork
                studio={graph.entity}
                size={84}
                surface="wide"
                allowed={clientPolicy.imagesAllowed}
                alt={t`${graph.entity.name} cover`}
                className="h-full w-full"
              />
            ) : (
              <div className="flex h-full items-center justify-center" aria-hidden="true">
                <PhotoIcon className="h-10 w-10 text-pearl-600" />
              </div>
            )}
          </div>
          <div
            className={`min-w-0 ${kind === 'studio' ? 'contents md:flex md:flex-col md:justify-center md:p-5' : 'contents'}`}
          >
            <div
              className={
                kind === 'performer'
                  ? 'flex min-w-0 flex-wrap items-start justify-between gap-1 md:gap-3'
                  : 'flex min-w-0 flex-col items-start justify-between gap-1 md:flex-row md:flex-wrap md:gap-3'
              }
            >
              <div
                className={`min-w-0 max-w-full break-words ${kind === 'studio' ? 'md:flex-[1_1_120px]' : 'flex-[1_1_120px]'}`}
              >
                <h1
                  className={`font-semibold tracking-tight text-pearl-50 ${kind === 'studio' ? 'text-2xl sm:text-3xl' : 'text-2xl md:text-4xl'}`}
                >
                  <bdi>{graph.entity.name}</bdi>
                </h1>
                {aliases && (
                  <p
                    className={`mt-2 text-sm leading-6 text-pearl-400 ${kind === 'performer' ? 'line-clamp-2' : ''}`}
                  >
                    <span className="text-pearl-500">{t`Also Known As:`}</span> {aliases}
                  </p>
                )}
                {kind !== 'performer' &&
                  !mobileStudio &&
                  formatProfileValue(claimValue('disambiguation')) && (
                    <p className="mt-2 text-sm text-pearl-500">
                      {formatProfileValue(claimValue('disambiguation'))}
                    </p>
                  )}
                {(kind === 'performer' || mobileStudio) && (
                  <div className="mt-1 flex flex-wrap items-center gap-x-4 text-sm text-pearl-400">
                    {titleCounts}
                    {(performerProfile || isMobile) && (
                      <button
                        id={`${profileTabsId}-about-button`}
                        type="button"
                        aria-label={
                          kind === 'performer' ? t`About this performer` : t`About this studio`
                        }
                        aria-expanded={aboutExpanded}
                        aria-controls={`${profileTabsId}-about-panel`}
                        onClick={() =>
                          performerProfile
                            ? setPerformerAbout({
                                identity: profileIdentity,
                                expanded: !aboutExpanded,
                              })
                            : selectProfileSection(activeSection === 'about' ? 'scenes' : 'about')
                        }
                        className={`min-h-[44px] min-w-[44px] text-start underline underline-offset-4 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 ${aboutExpanded ? 'text-crimson-300' : 'text-pearl-400'}`}
                      >{t`About`}</button>
                    )}
                  </div>
                )}
                {kind === 'studio' && !mobileStudio && (
                  <p className="mt-2 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm text-pearl-400">
                    {titleCounts}
                    {subStudioCount > 0 && (
                      <>
                        {titleTotal > 0 && (
                          <span className="text-pearl-600" aria-hidden="true">
                            ·
                          </span>
                        )}
                        <span>
                          {subStudioCount} {t`Sub-Studios`}
                        </span>
                      </>
                    )}
                    {links.map((link, index) => (
                      <span key={link.href} className="contents">
                        {(index > 0 || titleTotal > 0 || subStudioCount > 0) && (
                          <span className="text-pearl-600" aria-hidden="true">
                            ·
                          </span>
                        )}
                        <a
                          href={link.href}
                          target="_blank"
                          rel="noreferrer"
                          className="text-crimson-300 underline-offset-4 hover:text-crimson-200 hover:underline"
                        >
                          {link.label}
                        </a>
                      </span>
                    ))}
                  </p>
                )}
              </div>
              <div className="flex shrink-0 items-center gap-2">
                {collectionsAvailable && kind === 'performer' && (
                  <ReleaseFollowButton
                    libraryId={libraryId}
                    performerId={graph.entity.id}
                    name={graph.entity.name}
                    sourceActorId={
                      graph.externalAliases.find((alias) => alias.namespace === 'javdb')?.externalId
                    }
                  />
                )}
                {bookmarkError === graph.entity.id && (
                  <span role="alert">{t`Could not complete this action. Try again.`}</span>
                )}
                {collectionsAvailable && (
                  <button
                    type="button"
                    aria-label={saved ? t`Remove from collection` : t`Save to collection`}
                    aria-pressed={saved}
                    onClick={() => {
                      setBookmarkError('');
                      void toggleFavorite().catch(() => setBookmarkError(graph.entity.id));
                    }}
                    className="inline-flex h-11 w-11 shrink-0 items-center justify-center rounded-md text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                  >
                    <BookmarkIcon
                      className={`h-5 w-5 ${saved ? 'fill-crimson-500 text-crimson-500' : ''}`}
                      aria-hidden="true"
                    />
                  </button>
                )}
                {/* Studios and performers share the forced refresh and fingerprints. */}
                {isAdmin && (
                  <Menu as="div" className="relative">
                    <MenuButton
                      disabled={studioAction === 'running'}
                      className="inline-flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md border border-noir-600 px-3 text-pearl-200 transition-colors hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
                    >
                      <EllipsisHorizontalIcon className="h-5 w-5" aria-hidden="true" />
                      <span className="sr-only">
                        {studioAction === 'running' ? t`Queuing…` : t`Actions`}
                      </span>
                    </MenuButton>
                    <MenuItems
                      anchor="bottom end"
                      className="z-50 w-64 rounded-md border border-noir-600 bg-noir-900 p-1 shadow-lg [--anchor-gap:4px] focus:outline-none"
                    >
                      <MenuItem>
                        <button
                          type="button"
                          className="block min-h-[44px] w-full rounded px-3 text-start text-sm text-pearl-100 data-[focus]:bg-noir-800"
                          onClick={() => {
                            setStudioAction('running');
                            setStudioActionNotice('');
                            void (
                              kind === 'performer'
                                ? forcePerformerMetadataRefresh(libraryId, graph.entity.id)
                                : forceStudioMetadataRefresh(libraryId, graph.entity.id)
                            )
                              .then((result) => {
                                setStudioAction('done');
                                setStudioActionNotice(
                                  kind === 'performer'
                                    ? result.queued === 0
                                      ? t`This performer's metadata refresh is already queued.`
                                      : t`Queued ${result.queued} metadata refreshes for this performer and their scenes.`
                                    : result.queued === 0
                                      ? t`This studio's metadata refresh is already queued.`
                                      : t`Queued ${result.queued} metadata refreshes for this studio and its scenes.`
                                );
                              })
                              .catch((error: unknown) => {
                                setStudioAction('error');
                                setStudioActionNotice(
                                  error instanceof Error
                                    ? error.message
                                    : t`Metadata refresh could not be queued.`
                                );
                              });
                          }}
                        >
                          {kind === 'performer' ? t`Refresh metadata` : t`Force refresh metadata`}
                        </button>
                      </MenuItem>
                      <MenuItem>
                        <button
                          type="button"
                          className="block min-h-[44px] w-full rounded px-3 text-start text-sm text-pearl-100 data-[focus]:bg-noir-800"
                          onClick={() => {
                            setStudioAction('running');
                            setStudioActionNotice('');
                            void (
                              kind === 'performer'
                                ? forcePerformerFingerprints(libraryId, graph.entity.id)
                                : forceStudioFingerprints(libraryId, graph.entity.id)
                            )
                              .then((result) => {
                                setStudioAction('done');
                                setStudioActionNotice(studioFingerprintMessage(result, kind));
                              })
                              .catch((error: unknown) => {
                                setStudioAction('error');
                                setStudioActionNotice(
                                  error instanceof Error
                                    ? error.message
                                    : t`Fingerprint jobs could not be queued.`
                                );
                              });
                          }}
                        >
                          {t`Force missing fingerprints`}
                        </button>
                      </MenuItem>
                    </MenuItems>
                  </Menu>
                )}
                {isAdmin && (
                  <button
                    type="button"
                    onClick={() => {
                      void navigate({
                        to: kind === 'performer' ? '/performer/$id/edit' : '/studio/$id/edit',
                        params: { id: graph.entity.id },
                        search: { library: libraryId },
                      });
                    }}
                    aria-label={editLabel}
                    className="inline-flex min-h-[44px] min-w-[44px] shrink-0 items-center justify-center gap-2 rounded-md px-3 text-sm text-pearl-200 transition-colors hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                  >
                    <PencilSquareIcon className="h-5 w-5" aria-hidden="true" />
                    <span className="sr-only md:not-sr-only">{t`Edit`}</span>
                  </button>
                )}
              </div>
            </div>
            {headerProfileEntries.length > 0 && (
              <dl className="col-span-2 grid grid-cols-2 gap-x-6 gap-y-4 border-t border-noir-700 pt-4 md:col-span-1 md:col-start-2 md:border-0 md:pt-0 lg:grid-cols-4">
                {headerProfileEntries.map(({ field, label, value }) => (
                  <div key={field} className="min-w-0 break-words">
                    <dt className="text-xs text-pearl-500">{label}</dt>
                    <dd className="mt-1 text-sm leading-5 text-pearl-200">{value}</dd>
                  </div>
                ))}
              </dl>
            )}
            {kind === 'studio' && graph.parent && (
              <div className="col-span-2 mt-3 text-sm text-pearl-400">
                <span>{t`Parent Studio`}: </span>
                <Link
                  to="/studio/$id"
                  params={{ id: graph.parent.id }}
                  search={{}}
                  className="text-pearl-200 underline-offset-4 hover:text-pearl-50 hover:underline"
                >
                  <bdi>{graph.parent.name}</bdi>
                </Link>
              </div>
            )}
            {studioActionNotice ? (
              <p
                role="status"
                className={`col-span-2 mt-3 text-sm ${studioAction === 'error' ? 'text-crimson-300' : 'text-pearl-400'}`}
              >
                {studioActionNotice}
              </p>
            ) : null}
            <div
              id={`${profileTabsId}-about-panel`}
              role={performerProfile || isMobile ? 'region' : undefined}
              aria-labelledby={
                performerProfile || isMobile ? `${profileTabsId}-about-button` : undefined
              }
              tabIndex={performerProfile || isMobile ? 0 : undefined}
              hidden={(performerProfile || isMobile) && !aboutExpanded}
              className={
                performerProfile
                  ? 'col-span-2 min-w-0 border-t border-noir-700 pt-1'
                  : isMobile
                    ? 'col-span-2 min-w-0'
                    : 'contents'
              }
            >
              {performerProfile && aliases && (
                <p className="mt-4 max-w-prose text-sm leading-6 text-pearl-400">
                  <span className="text-pearl-500">{t`Also Known As:`}</span> {aliases}
                </p>
              )}
              {performerProfile && formatProfileValue(claimValue('disambiguation')) && (
                <p className="mt-4 text-sm text-pearl-500">
                  {formatProfileValue(claimValue('disambiguation'))}
                </p>
              )}

              {graph.entity.description && (
                <p
                  className={`${kind === 'studio' ? 'mt-3' : 'mt-6'} max-w-3xl text-sm leading-6 text-pearl-300`}
                >
                  {graph.entity.description}
                </p>
              )}

              {mobileStudio && (
                <div className="mt-3 flex flex-wrap gap-x-4 gap-y-2 text-sm text-pearl-400">
                  {subStudioCount > 0 && (
                    <span>
                      {subStudioCount} {t`Sub-Studios`}
                    </span>
                  )}
                  {links.map((link) => (
                    <a
                      key={link.href}
                      href={link.href}
                      target="_blank"
                      rel="noreferrer"
                      className="break-all text-crimson-300 underline-offset-4 hover:text-crimson-200 hover:underline"
                    >
                      {link.label}
                    </a>
                  ))}
                </div>
              )}

              {profileEntries.length > 0 && (
                <section className="mt-7" aria-labelledby="entity-profile-heading">
                  <h2 id="entity-profile-heading" className="text-base font-medium text-pearl-100">
                    {t`Details`}
                  </h2>
                  <dl className="mt-4 grid grid-cols-2 gap-x-4 gap-y-5 sm:gap-x-8 lg:grid-cols-4">
                    {compactProfileEntries.map(({ field, label, value }) => (
                      <div key={field} className="min-w-0 max-w-full break-words">
                        <dt className="text-xs text-pearl-500">{label}</dt>
                        <dd className="mt-1 text-sm leading-5 text-pearl-200">{value}</dd>
                      </div>
                    ))}
                  </dl>
                  {narrativeProfileEntries.length > 0 && (
                    <dl className="mt-6 grid gap-5 border-t border-noir-700 pt-5 lg:grid-cols-2">
                      {narrativeProfileEntries.map(({ field, label, value }) => (
                        <div key={field} className="min-w-0">
                          <dt className="text-xs text-pearl-500">{label}</dt>
                          <dd className="mt-1 max-w-prose text-sm leading-6 text-pearl-200">
                            {value}
                          </dd>
                        </div>
                      ))}
                    </dl>
                  )}
                </section>
              )}

              {kind === 'performer' && links.length > 0 && (
                <section className="mt-7" aria-labelledby="entity-links-heading">
                  <h2 id="entity-links-heading" className="text-sm font-medium text-pearl-300">
                    {t`Links`}
                  </h2>
                  <div className="mt-3 flex flex-wrap gap-x-5 gap-y-2">
                    {links.map((link) => (
                      <a
                        key={link.href}
                        href={link.href}
                        target="_blank"
                        rel="noreferrer"
                        className="text-sm text-crimson-300 underline-offset-4 hover:text-crimson-200 hover:underline"
                      >
                        {link.label}
                      </a>
                    ))}
                  </div>
                </section>
              )}
            </div>
          </div>
        </div>
      </header>

      {/* Always there, so that a screen reader announces the note when a block arrives. */}
      <p
        role="status"
        className={
          youBlockedThis
            ? 'mt-4 flex flex-wrap items-center gap-x-3 rounded-lg border border-noir-700 bg-noir-850 px-4 py-1 text-sm text-pearl-200'
            : undefined
        }
      >
        {youBlockedThis && (
          <>
            {t`You blocked this.`}
            <Link
              to="/settings"
              hash="privacy"
              className="inline-flex min-h-11 items-center text-crimson-300 underline underline-offset-4 hover:text-crimson-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >{t`Unblock in Settings`}</Link>
          </>
        )}
      </p>

      {sectionNavigation}

      {kind === 'studio' && (
        <section
          id={`${profileTabsId}-studios-panel`}
          role={sectionTabs ? 'tabpanel' : undefined}
          tabIndex={sectionTabs ? 0 : undefined}
          hidden={activeSection !== 'studios'}
          className="py-5 md:py-6"
          aria-labelledby={sectionTabs ? `${profileTabsId}-studios-tab` : 'related-studios-heading'}
        >
          <h2 id="related-studios-heading" className={sectionHeadingClass}>
            {t`Sub-Studios`}{' '}
            <span className="font-normal text-pearl-500">({subStudios.length})</span>
          </h2>
          {subStudios.length === 0 && (
            <p className="mt-5 text-sm text-pearl-500">{t`No studios found`}</p>
          )}
          <div className="mt-3 grid grid-cols-2 gap-x-4 gap-y-6 sm:grid-cols-3 lg:grid-cols-6">
            {subStudios.map((studio) => (
              <Link
                key={studio.id}
                to="/studio/$id"
                params={{ id: studio.id }}
                search={{}}
                aria-label={`${studio.name}, ${studio.sceneCount} ${t`Scenes`}`}
                className="group min-w-0 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              >
                <div className="flex aspect-video items-center justify-center overflow-hidden rounded-md border border-noir-700 bg-noir-900 p-3 transition-colors group-hover:border-noir-600">
                  {studio.artworkState === 'ready' && studio.artworkUrl ? (
                    <StudioLogo
                      src={studio.artworkUrl}
                      tone={studio.artworkTone}
                      allowed={clientPolicy.imagesAllowed}
                      alt=""
                      className="h-full w-full object-contain"
                    />
                  ) : studio.markUrl ? (
                    <StudioArtwork
                      studio={studio}
                      size={96}
                      surface="wide"
                      allowed={clientPolicy.imagesAllowed}
                      className="h-full w-full"
                    />
                  ) : (
                    <PhotoIcon className="h-7 w-7 text-pearl-600" aria-hidden="true" />
                  )}
                </div>
                <h3 className="mt-2 truncate text-sm font-medium text-pearl-100 group-hover:text-pearl-50">
                  <bdi>{studio.name}</bdi>
                </h3>
                <p className="mt-1 text-xs text-pearl-500">
                  {studio.sceneCount} {t`Scenes`}
                </p>
              </Link>
            ))}
          </div>
        </section>
      )}

      {clientPolicy.galleriesAllowed && showGalleries && (
        <section
          id={`${profileTabsId}-galleries-panel`}
          role={sectionTabs ? 'tabpanel' : undefined}
          tabIndex={sectionTabs ? 0 : undefined}
          hidden={sectionTabs && activeSection !== 'galleries'}
          className="border-b border-noir-700 py-5 md:py-6"
          aria-labelledby={
            sectionTabs ? `${profileTabsId}-galleries-tab` : 'performer-galleries-heading'
          }
        >
          <h2 id="performer-galleries-heading" className={sectionHeadingClass}>
            {t`Galleries`}{' '}
            <span className="font-normal text-pearl-500">
              ({galleriesQuery.data?.pages[0]?.total ?? 0})
            </span>
          </h2>
          {galleries.length === 0 &&
            (galleriesQuery.isFetching ? (
              <p role="status" className="mt-5 text-sm text-pearl-500">{t`Loading galleries…`}</p>
            ) : galleriesQuery.isError ? (
              <div className="mt-5 text-sm text-pearl-400">
                <p role="alert">{t`Could not load galleries.`}</p>
                <button
                  type="button"
                  onClick={() => void galleriesQuery.refetch()}
                  className="min-h-[44px] underline underline-offset-4"
                >{t`Try again`}</button>
              </div>
            ) : (
              <p className="mt-5 text-sm text-pearl-500">{t`No galleries yet`}</p>
            ))}
          {galleries.length > 0 && (
            <React.Suspense fallback={<p role="status">{t`Loading galleries…`}</p>}>
              <PerformerGalleryCards
                canEdit={isAdmin}
                key={graph.entity.id}
                galleries={galleries}
                libraryId={libraryId}
                imagesAllowed={clientPolicy.imagesAllowed}
                performerId={performerProfile ? graph.entity.id : undefined}
                initialSource={typeof search.source === 'string' ? search.source : undefined}
              />
            </React.Suspense>
          )}
          {galleriesQuery.hasNextPage && (
            <button
              type="button"
              disabled={galleriesQuery.isFetchingNextPage}
              onClick={() => galleriesQuery.fetchNextPage()}
              className="mt-5 min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 disabled:opacity-50"
            >
              {galleriesQuery.isFetchingNextPage ? t`Loading…` : t`Load more galleries`}
            </button>
          )}
          {galleriesQuery.isFetchNextPageError && (
            <p
              role="alert"
              className="mt-3 text-sm text-crimson-300"
            >{t`More galleries could not be loaded. Try again.`}</p>
          )}
        </section>
      )}

      {performerProfile && !youBlockedThis && (
        <section
          id={`${profileTabsId}-recommended-panel`}
          role="tabpanel"
          tabIndex={0}
          hidden={activeSection !== 'recommended'}
          className="py-6"
          aria-labelledby={`${profileTabsId}-recommended-tab`}
        >
          {activeSection === 'recommended' && (
            <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
              <PerformerRecommendations
                libraryId={libraryId}
                performerId={graph.entity.id}
                video={video}
                imagesAllowed={clientPolicy.imagesAllowed}
                isAdmin={isAdmin}
                headingHidden={sectionTabs}
              />
            </React.Suspense>
          )}
        </section>
      )}

      {profileTabs.map(({ section }) =>
        section === 'scenes' || section === 'films' ? (
          <section
            key={section}
            id={`${profileTabsId}-${section}-panel`}
            role={sectionTabs ? 'tabpanel' : undefined}
            tabIndex={sectionTabs ? 0 : undefined}
            hidden={sectionTabs && activeSection !== section}
            className="py-5 md:py-6"
            aria-labelledby={
              sectionTabs ? `${profileTabsId}-${section}-tab` : 'related-scenes-heading'
            }
          >
            <h2 id="related-scenes-heading" className={sectionHeadingClass}>
              {section === 'films' ? t`Films` : t`Scenes`}{' '}
              <span className="font-normal text-pearl-500">
                ({section === 'films' ? filmTotal : sceneTotal})
              </span>
            </h2>
            {(section === 'films') !== filmSelected ? null : scenesQuery.isPending ? (
              <p className="mt-5 text-sm text-pearl-500">{t`Loading…`}</p>
            ) : scenesQuery.isError && scenes.length === 0 ? (
              <div className="mt-5 text-sm text-pearl-400">
                <p role="alert">
                  {filmSelected ? t`Films could not be loaded.` : t`Scenes could not be loaded.`}
                </p>
                <button
                  type="button"
                  onClick={() => void scenesQuery.refetch()}
                  className="mt-2 min-h-11 underline underline-offset-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                >{t`Try again`}</button>
              </div>
            ) : scenes.length > 0 ? (
              <>
                <VirtualSceneGrid
                  listKey={JSON.stringify([
                    'entity-scenes',
                    libraryId,
                    kind,
                    sceneEntityID,
                    vrFilter,
                    section,
                  ])}
                  posters={filmSelected}
                  vertical={!filmSelected && vrFilter === 'clips'}
                  items={scenes}
                  offset={sceneWindowOffset(scenesQuery.data?.pages ?? [])}
                  total={filmSelected ? filmTotal : sceneTotal}
                  className="mt-5"
                  renderItem={(scene) => (
                    <CanonicalSceneCard
                      compactPoster
                      verticalPoster={!filmSelected && vrFilter === 'clips'}
                      scene={scene}
                      imagesAllowed={clientPolicy.imagesAllowed}
                      showUnorganizedStatus={isAdmin && scene.organized === false}
                      onOpen={() =>
                        saveCanonicalContinuation(
                          scenes.map((item) => ({
                            canonicalSceneId: item.id,
                            availability: 'available',
                          })),
                          scene.id
                        )
                      }
                    />
                  )}
                  hasNextPage={Boolean(scenesQuery.hasNextPage)}
                  isFetchingNextPage={scenesQuery.isFetchingNextPage}
                  onLoadNext={loadNextScenes}
                  hasPreviousPage={Boolean(scenesQuery.hasPreviousPage)}
                  isFetchingPreviousPage={scenesQuery.isFetchingPreviousPage}
                  onLoadPrevious={loadPreviousScenes}
                  autoLoadPaused={
                    scenesQuery.isFetchNextPageError || scenesQuery.isFetchPreviousPageError
                  }
                />
              </>
            ) : (
              <p className="mt-4 text-sm text-pearl-500">
                {filmSelected
                  ? t`No related films are available.`
                  : t`No related scenes are available.`}
              </p>
            )}
          </section>
        ) : null
      )}
    </article>
  );
};

export default CanonicalEntityDetail;
