import type { CanonicalScene, UpdateCanonicalSceneRequest } from '../platform/velvet/generated';

export const metadataFields = [
  'description',
  'releaseDate',
  'studioCode',
  'director',
  'urls',
  'customFields',
] as const;
export type MetadataField = (typeof metadataFields)[number];
export interface SceneMetadataDraft {
  description: string;
  releaseDate: string;
  studioCode: string;
  director: string;
  urls: string;
  customFields: { key: string; value: string }[];
}
export type EditableSceneMetadata = Pick<
  CanonicalScene,
  MetadataField | 'metadataOverrides' | 'contentType' | 'contentTypeOverride'
>;

export function metadataDraft(scene?: EditableSceneMetadata): SceneMetadataDraft {
  return {
    description: scene?.description ?? '',
    releaseDate: scene?.releaseDate ?? '',
    studioCode: scene?.studioCode ?? '',
    director: scene?.director ?? '',
    urls: (scene?.urls ?? []).join('\n'),
    customFields: Object.entries(scene?.customFields ?? {}).map(([key, value]) => ({ key, value })),
  };
}

export function metadataPatch(
  draft: SceneMetadataDraft,
  dirty: Set<string>,
  resets: MetadataField[]
): Partial<UpdateCanonicalSceneRequest> {
  const result: Partial<UpdateCanonicalSceneRequest> = {};
  for (const field of metadataFields) {
    if (!dirty.has(field) || resets.includes(field)) continue;
    if (field === 'urls')
      result.urls = draft.urls
        .split('\n')
        .map((value) => value.trim())
        .filter(Boolean);
    else if (field === 'customFields')
      result.customFields = Object.fromEntries(
        draft.customFields.map(({ key, value }) => [key.trim(), value])
      );
    else result[field] = draft[field];
  }
  if (resets.length) result.resetFields = resets;
  return result;
}
