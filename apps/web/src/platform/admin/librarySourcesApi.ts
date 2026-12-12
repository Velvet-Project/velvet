import {
  applySourceTypes as sdkApplySourceTypes,
  resolveSourceConflict as sdkResolveSourceConflict,
  reviewSourceTypes as sdkReviewSourceTypes,
  type SourceChoice,
  browseSourceDirectories as sdkBrowseSourceDirectories,
  createLibrary as sdkCreateLibrary,
  createLibrarySourceInLibrary as sdkCreateLibrarySource,
  deleteLibrary as sdkDeleteLibrary,
  deleteLibrarySourceInLibrary as sdkDeleteLibrarySource,
  listLibrarySourcesByLibrary as sdkListLibrarySources,
  updateLibrarySourceInLibrary as sdkUpdateLibrarySource,
  type CreateLibraryRequest,
  type CreateLibrarySourceRequest,
  type Library,
  type LibrarySource,
  type SourceDirectoryPage,
  type UpdateLibrarySourceRequest,
} from '../velvet/generated';
import { callVelvetSdk, compatibleVelvetSignal, VelvetSdkError } from '../velvet/sdkTransport';
export type {
  CreateLibraryRequest as CreateLibraryInput,
  CreateLibrarySourceRequest as CreateLibrarySourceInput,
  Library,
  LibrarySource,
  LibrarySourceKind,
  LibrarySourceContentType,
  SourceChoice,
  SourceSuggestion,
  SourceOrganization,
  SourceFolderRule,
  SourceDirectoryItem,
  SourceDirectoryPage,
  UpdateLibrarySourceRequest as UpdateLibrarySourceInput,
} from '../velvet/generated';

export const createLibrary = async (input: CreateLibraryRequest): Promise<Library> =>
  callVelvetSdk(() => sdkCreateLibrary({ body: input, throwOnError: true }));

export interface LibraryContents {
  sourceCount: number;
  sceneCount: number;
}

/** Velvet Server refused to delete a library that still has sources or scenes. */
export class LibraryNotEmptyError extends Error {
  readonly contents: LibraryContents;

  constructor(message: string, contents: LibraryContents) {
    super(message);
    this.name = 'LibraryNotEmptyError';
    this.contents = contents;
  }
}

const countFrom = (details: Readonly<Record<string, unknown>> | undefined, key: string): number => {
  const value = details?.[key];
  return typeof value === 'number' && Number.isInteger(value) && value >= 0 ? value : 0;
};

/**
 * Deletes a library. A library with sources or scenes is removed, with its catalog, only when
 * `confirm` is set; otherwise this rejects with {@link LibraryNotEmptyError}.
 */
export const deleteLibrary = async (
  libraryId: string,
  options: { confirm?: boolean } = {}
): Promise<void> => {
  try {
    await callVelvetSdk(() =>
      sdkDeleteLibrary({
        path: { libraryId },
        query: options.confirm ? { confirm: libraryId } : undefined,
        throwOnError: true,
      })
    );
  } catch (error) {
    if (error instanceof VelvetSdkError && error.code === 'library_not_empty') {
      throw new LibraryNotEmptyError(error.message, {
        sourceCount: countFrom(error.details, 'sourceCount'),
        sceneCount: countFrom(error.details, 'sceneCount'),
      });
    }
    throw error;
  }
};

export const browseSourceDirectories = async (
  path?: string,
  signal?: AbortSignal
): Promise<SourceDirectoryPage> =>
  callVelvetSdk(() =>
    sdkBrowseSourceDirectories({
      query: path ? { path } : undefined,
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const listLibrarySources = async (
  libraryId: string,
  signal?: AbortSignal
): Promise<LibrarySource[]> =>
  (
    await callVelvetSdk(() =>
      sdkListLibrarySources({
        path: { libraryId },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items;

export const createLibrarySource = async (
  libraryId: string,
  input: CreateLibrarySourceRequest
): Promise<LibrarySource> =>
  callVelvetSdk(() =>
    sdkCreateLibrarySource({ path: { libraryId }, body: input, throwOnError: true })
  );

export const updateLibrarySource = async (
  libraryId: string,
  sourceId: string,
  input: UpdateLibrarySourceRequest
): Promise<LibrarySource> =>
  callVelvetSdk(() =>
    sdkUpdateLibrarySource({ path: { libraryId, sourceId }, body: input, throwOnError: true })
  );

export const deleteLibrarySource = async (libraryId: string, sourceId: string): Promise<void> => {
  await callVelvetSdk(() =>
    sdkDeleteLibrarySource({ path: { libraryId, sourceId }, throwOnError: true })
  );
};

export const reviewSourceTypes = async (libraryId: string, signal: AbortSignal) =>
  (
    await callVelvetSdk(() =>
      sdkReviewSourceTypes({
        path: { libraryId },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items;

export const applySourceTypes = async (libraryId: string, items: SourceChoice[]) =>
  callVelvetSdk(() =>
    sdkApplySourceTypes({ path: { libraryId }, body: { items }, throwOnError: true })
  );

export const resolveSourceConflict = async (
  libraryId: string,
  sceneId: string,
  contentType: 'scene' | 'film'
): Promise<void> => {
  await callVelvetSdk(() =>
    sdkResolveSourceConflict({
      path: { libraryId },
      body: { sceneId, contentType },
      throwOnError: true,
    })
  );
};
