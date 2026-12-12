import type {
  PerformerProposal,
  PerformerProposalPerformer,
  PerformerProposalProfile,
} from '../../../../platform/admin/performerProposalsApi';

/** A provider ID as the queue shows it: shortened, with its provider page when Velvet knows it. */
export interface ReviewProviderId {
  namespace: string;
  externalId: string;
  url?: string;
  retiredInto?: string;
}

/**
 * One column of a review item: a Velvet record, or one provider's profile of an ID
 * a record holds (each StashDB person of a split, a provider ID proposed to move).
 */
export interface ReviewColumn {
  key: string;
  kind: 'record' | 'person' | 'moving';
  /** The record the column is, or holds the ID. */
  performer: PerformerProposalPerformer;
  /** The provider ID a person or moving column shows. */
  providerId?: ReviewProviderId;
  name: string;
  artworkUrl?: string;
  values: ReviewValues;
  providerIds: ReviewProviderId[];
  retiredIds: number;
}

/** The compared fields, as display text; an empty value is unknown. */
export interface ReviewValues {
  disambiguation: string;
  country: string;
  birthDate: string;
  career: string;
  height: string;
  hairEyes: string;
  measurements: string;
  akaCount: string;
  links: string[];
  studios: string[];
  sceneCount: string;
}

export type ReviewField = keyof ReviewValues;

export const reviewFields: ReviewField[] = [
  'disambiguation',
  'country',
  'birthDate',
  'career',
  'height',
  'hairEyes',
  'measurements',
  'akaCount',
  'links',
  'studios',
  'sceneCount',
];

export const isStashDBNamespace = (namespace: string): boolean =>
  namespace === 'stashdb' || namespace.startsWith('stash-box:stashdb.org:');

/**
 * The provider a namespace names, as Core compares provider IDs (PerformerIDProvider): a Stash
 * import's StashDB or ThePornDB namespace is that provider.
 */
export const providerOf = (namespace: string): string => {
  const trimmed = namespace.trim();
  if (isStashDBNamespace(trimmed)) return 'stashdb';
  const host = /^stash-box:([^:]*):/.exec(trimmed)?.[1];
  if (host === undefined) return trimmed;
  return host === 'theporndb.net' || host === 'theporndb.com' ? 'theporndb' : `stash-box:${host}`;
};

/** The ID's first eight characters, the way the queue names it. */
export const shortId = (externalId: string): string =>
  externalId.length > 8 ? externalId.slice(0, 8) : externalId;

const titleCase = (value: string | undefined): string =>
  (value ?? '')
    .trim()
    .toLowerCase()
    .replace(/_/g, ' ')
    .replace(/(^|\s)\p{L}/gu, (letter) => letter.toUpperCase());

const careerOf = (profile: PerformerProposalProfile | undefined): string => {
  if (!profile?.careerStartYear && !profile?.careerEndYear) return '';
  return `${profile.careerStartYear ?? '?'}–${profile.careerEndYear ?? ''}`;
};

const hairEyesOf = (profile: PerformerProposalProfile | undefined): string =>
  [titleCase(profile?.hairColor), titleCase(profile?.eyeColor)]
    .map((value) => value || '?')
    .join(' / ')
    .replace(/^\? \/ \?$/, '');

const valuesOf = (
  profile: PerformerProposalProfile | undefined,
  fallback: {
    disambiguation?: string;
    country?: string;
    birthDate?: string;
    akaCount?: number;
    sceneCount?: number;
  } = {}
): ReviewValues => ({
  disambiguation: profile?.disambiguation || fallback.disambiguation || '',
  country: profile?.country || fallback.country || '',
  birthDate: profile?.birthDate || fallback.birthDate || '',
  career: careerOf(profile),
  height: profile?.heightCm ? String(profile.heightCm) : '',
  hairEyes: hairEyesOf(profile),
  measurements: profile?.measurements ?? '',
  akaCount: String(profile?.akaCount ?? fallback.akaCount ?? 0),
  links: profile?.links ?? [],
  studios: profile?.studios ?? [],
  sceneCount:
    profile?.sceneCount !== undefined
      ? String(profile.sceneCount)
      : fallback.sceneCount !== undefined
        ? String(fallback.sceneCount)
        : '',
});

const providerIdsOf = (performer: PerformerProposalPerformer): ReviewProviderId[] =>
  performer.providerIds.filter((id) => !id.retiredInto);

const recordColumn = (performer: PerformerProposalPerformer): ReviewColumn => ({
  key: `record:${performer.id}`,
  kind: 'record',
  performer,
  name: performer.name,
  artworkUrl: performer.artworkUrl,
  values: valuesOf(performer.profile, {
    disambiguation: performer.disambiguation,
    country: performer.country,
    birthDate: performer.birthDate,
    akaCount: performer.aliases.length,
    sceneCount: performer.sceneCount,
  }),
  providerIds: providerIdsOf(performer),
  retiredIds: performer.providerIds.filter((id) => id.retiredInto).length,
});

/** The name a scene of the item credits a provider ID by, if one does. */
const creditedName = (proposal: PerformerProposal, id: ReviewProviderId): string => {
  for (const scene of proposal.scenes ?? []) {
    for (const credit of scene.credits) {
      if (
        credit.externalId === id.externalId &&
        providerOf(credit.namespace) === providerOf(id.namespace) &&
        credit.name?.trim()
      ) {
        return credit.name.trim();
      }
    }
  }
  return '';
};

/**
 * A column of one provider ID, by that provider's own profile. Its name is the provider's, else the
 * name a scene credits the ID by, else the short ID: never the record's name, which on a split is
 * often the other person's.
 */
const providerColumn = (
  proposal: PerformerProposal,
  kind: 'person' | 'moving',
  performer: PerformerProposalPerformer,
  id: ReviewProviderId
): ReviewColumn => {
  const profile = performer.providerProfiles?.find(
    (candidate) => candidate.namespace === id.namespace && candidate.externalId === id.externalId
  );
  const url =
    profile?.url ??
    performer.providerIds.find(
      (held) => held.namespace === id.namespace && held.externalId === id.externalId
    )?.url ??
    id.url;
  return {
    key: `${kind}:${id.namespace}:${id.externalId}`,
    kind,
    performer,
    providerId: { namespace: id.namespace, externalId: id.externalId, url },
    name: profile?.profile.name?.trim() || creditedName(proposal, id) || shortId(id.externalId),
    values: valuesOf(profile?.profile),
    providerIds: [{ namespace: id.namespace, externalId: id.externalId, url }],
    retiredIds: 0,
  };
};

/**
 * The columns of an item: a split shows each StashDB person its record holds (each by that
 * provider's own profile); a provider ID move shows the source record, the moving ID's own profile
 * and the destination; any other item shows each record.
 */
export const reviewColumns = (proposal: PerformerProposal): ReviewColumn[] => {
  const present = proposal.performers.filter((performer) => !performer.missing);
  if (proposal.kind === 'split' && present.length > 0) {
    const record = present[0];
    const people: ReviewProviderId[] = [];
    const add = (id: ReviewProviderId) => {
      if (
        !people.some(
          (person) =>
            isStashDBNamespace(person.namespace) === isStashDBNamespace(id.namespace) &&
            person.externalId === id.externalId
        )
      )
        people.push(id);
    };
    for (const profile of record.providerProfiles ?? []) {
      if (isStashDBNamespace(profile.namespace)) add(profile);
    }
    for (const id of providerIdsOf(record)) {
      if (isStashDBNamespace(id.namespace)) add(id);
    }
    for (const person of proposal.stashdbPeople) {
      add({ namespace: 'stashdb', externalId: person.externalId, url: person.url || undefined });
    }
    return people.map((id) => providerColumn(proposal, 'person', record, id));
  }
  const columns = present.map(recordColumn);
  const moves = proposal.providerIdMoves ?? [];
  if (proposal.reason === 'provider_id_rehome' && moves.length > 0) {
    const moving: ReviewColumn[] = [];
    for (const move of moves) {
      const source = present.find((performer) => performer.id === move.sourceId);
      if (
        !source ||
        moving.some((column) => column.key === `moving:${move.namespace}:${move.externalId}`)
      )
        continue;
      moving.push(
        providerColumn(proposal, 'moving', source, {
          namespace: move.namespace,
          externalId: move.externalId,
        })
      );
    }
    // Source, the moving IDs, then the destination: what moves sits between where it is and where
    // it would go.
    const sourceIndex = columns.findIndex((column) => column.performer.id === moves[0].sourceId);
    if (sourceIndex >= 0) {
      columns.splice(sourceIndex + 1, 0, ...moving);
    } else {
      columns.push(...moving);
    }
  }
  return columns;
};

const comparable = (field: ReviewField, values: ReviewValues): string => {
  const value = values[field];
  if (Array.isArray(value)) {
    return field === 'links'
      ? value
          .map((link) => link.trim().toLowerCase().replace(/\/+$/, ''))
          .sort()
          .join('\n')
      : '';
  }
  return value.trim().toLowerCase();
};

/**
 * The fields whose known values differ between the columns. An unknown value differs from nothing:
 * a stub with no birth date does not contradict one that has it. Studios and scene counts are
 * context, never a difference.
 */
export const differingFields = (columns: ReviewColumn[]): Set<ReviewField> => {
  const differing = new Set<ReviewField>();
  if (columns.length < 2) return differing;
  for (const field of reviewFields) {
    if (field === 'studios' || field === 'sceneCount' || field === 'akaCount') continue;
    const known = new Set(
      columns.map((column) => comparable(field, column.values)).filter((value) => value !== '')
    );
    if (known.size > 1) differing.add(field);
  }
  return differing;
};

/** The identifying fields a column shares with another (same known value), for "matches" lines. */
export const sharedFields = (column: ReviewColumn, other: ReviewColumn): ReviewField[] =>
  reviewFields.filter((field) => {
    if (field === 'studios' || field === 'sceneCount' || field === 'akaCount') return false;
    const value = comparable(field, column.values);
    return value !== '' && value === comparable(field, other.values);
  });
