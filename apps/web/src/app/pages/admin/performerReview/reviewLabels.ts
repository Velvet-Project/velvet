import { t } from '@lingui/core/macro';

import type {
  PerformerProposal,
  PerformerProposalReason,
} from '../../../../platform/admin/performerProposalsApi';
import { isStashDBNamespace, type ReviewField } from './reviewColumns';

export const reviewReasons: PerformerProposalReason[] = [
  'stashdb_people_differ',
  'contradicted',
  'name_only',
  'corroborated',
  'ambiguous_split',
  'scene_tie',
  'provider_id_rehome',
];

export const reasonLabel = (reason: PerformerProposalReason): string => {
  switch (reason) {
    case 'stashdb_people_differ':
      return t`StashDB lists two performers`;
    case 'contradicted':
      return t`Evidence disagrees`;
    case 'name_only':
      return t`Same name only`;
    case 'corroborated':
      return t`Corroborated`;
    case 'ambiguous_split':
      return t`One record, several StashDB performers`;
    case 'scene_tie':
      return t`Same name on a scene`;
    case 'provider_id_rehome':
      return t`Provider ID needs review`;
  }
};

export const reviewReason = (item: PerformerProposal): string =>
  item.reason === 'name_only' && item.corroborations.includes('stashdb_links_tmdb_person')
    ? t`Same name`
    : reasonLabel(item.reason);

export const evidenceLabel = (code: string): string => {
  switch (code) {
    case 'tmdb_people_differ':
      return t`Different TMDB person IDs`;
    case 'stashdb_links_tmdb_person':
      return t`StashDB links to this TMDB person`;
    case 'shared_scene':
      return t`Shared scene`;
    case 'resolved_by_scene_rule':
      return t`Resolved by the scene rule`;
    case 'links_other_record':
      return t`Links the other's provider page`;
    case 'shared_third_party_profile':
      return t`Same profile elsewhere`;
    case 'provider_redirect':
      return t`Provider redirect`;
    case 'stashdb_joined':
      return t`StashDB joined them`;
    case 'stashdb_people_differ':
      return t`StashDB lists different performers`;
    case 'gender_differs':
      return t`Different gender`;
    case 'birth_date_differs':
      return t`Different birth date`;
    case 'country_differs':
      return t`Different country`;
    case 'disambiguation_differs':
      return t`Different disambiguation`;
    case 'ambiguous_stashdb_performer':
      return t`Multiple StashDB performers match`;
    default:
      return code;
  }
};

/** Evidence the reason already says, so its chip would only repeat the reason. */
export const repeatsReason = (reason: PerformerProposalReason, code: string): boolean =>
  code === 'stashdb_people_differ' &&
  (reason === 'stashdb_people_differ' || reason === 'ambiguous_split');

export const fieldLabel = (field: ReviewField): string => {
  switch (field) {
    case 'disambiguation':
      return t`Disambiguation`;
    case 'country':
      return t`Country`;
    case 'birthDate':
      return t`Birth date`;
    case 'career':
      return t`Career`;
    case 'height':
      return t`Height (cm)`;
    case 'hairEyes':
      return t`Hair / eyes`;
    case 'measurements':
      return t`Measurements`;
    case 'akaCount':
      return t`AKAs`;
    case 'links':
      return t`Links`;
    case 'studios':
      return t`Studios`;
    case 'sceneCount':
      return t`Scenes`;
  }
};

/** A provider's name for a namespace, as an administrator knows it. */
export const providerLabel = (namespace: string): string => {
  if (isStashDBNamespace(namespace)) return 'StashDB';
  if (namespace === 'theporndb' || namespace.startsWith('stash-box:theporndb.')) return 'ThePornDB';
  if (namespace === 'fansdb' || namespace.startsWith('stash-box:fansdb.')) return 'FansDB';
  if (namespace === 'javdb') return 'JavDB';
  if (namespace === 'tmdb' || namespace === 'plugin-tmdb:person') return 'TMDB';
  return namespace;
};

/** A link's host, without "www.", for a compact label (iafd.com). */
export const linkLabel = (url: string): string => {
  try {
    return new URL(url).hostname.replace(/^www\./, '');
  } catch {
    return url;
  }
};

type ProviderIdMove = NonNullable<PerformerProposal['providerIdMoves']>[number];
export type ProfileEvidenceLine = NonNullable<ProviderIdMove['profileEvidence']>[number];

/** The name of a profile field a provider ID move compares. */
export const profileEvidenceFieldLabel = (field: ProfileEvidenceLine['field']): string => {
  switch (field) {
    case 'birth_date':
      return t`Birth date`;
    case 'iafd_url':
      return 'IAFD';
    case 'profile_url':
      return t`Links`;
    case 'country':
      return t`Country`;
    case 'height_cm':
      return t`Height (cm)`;
    case 'gender':
      return t`Gender`;
    case 'eye_color':
      return t`Eye color`;
  }
};

/** Whether a differing field blocks a provider ID move: a birth date or an IAFD page. */
export const blockingField = (field: ProfileEvidenceLine['field']): boolean =>
  field === 'birth_date' || field === 'iafd_url';

/**
 * One compared field of a provider ID move, as a sentence: whether the moving ID's own value
 * matches its current record or the proposed one, or both values when it differs.
 */
export const profileEvidenceText = ({
  field,
  record,
  agrees,
  value,
  other,
}: ProfileEvidenceLine) => {
  const label = profileEvidenceFieldLabel(field);
  if (record === 'source') {
    return agrees
      ? t`${label}: matches the current record (${value})`
      : t`${label}: ${value} on this ID, ${other} on the current record`;
  }
  return agrees
    ? t`${label}: matches the proposed record (${value})`
    : t`${label}: ${value} on this ID, ${other} on the proposed record`;
};
