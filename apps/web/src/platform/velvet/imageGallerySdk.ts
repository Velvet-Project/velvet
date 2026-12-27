import {
  bulkUpdateCatalogGalleries as sdkBulkUpdateCatalogGalleries,
  bulkUpdateCatalogImages as sdkBulkUpdateCatalogImages,
  createCatalogGallery as sdkCreateCatalogGallery,
  createCatalogImage as sdkCreateCatalogImage,
  deleteCatalogGallery as sdkDeleteCatalogGallery,
  deleteCatalogImage as sdkDeleteCatalogImage,
  exportImageGalleryCatalog as sdkExportImageGalleryCatalog,
  getCatalogGallery as sdkGetCatalogGallery,
  getCatalogImage as sdkGetCatalogImage,
  listCatalogGalleries as sdkListCatalogGalleries,
  listCatalogImages as sdkListCatalogImages,
  importImageGalleryCatalog as sdkImportImageGalleryCatalog,
  updateCatalogGallery as sdkUpdateCatalogGallery,
  updateCatalogImage as sdkUpdateCatalogImage,
  type BulkUpdateCatalogGalleryRequest,
  type BulkUpdateCatalogImageRequest,
  type CatalogGallery,
  type CatalogGalleryList,
  type CatalogImage,
  type CatalogImageList,
  type CreateCatalogGalleryRequest,
  type CreateCatalogImageRequest,
  type ImageGallerySnapshot,
  type UpdateCatalogGalleryRequest,
  type UpdateCatalogImageRequest,
} from './generated';
import type { SentExclusions } from '../settings/entityExclusions';
import { callVelvetSdk, compatibleVelvetSignal } from './sdkTransport';

export type {
  BulkUpdateCatalogGalleryRequest,
  BulkUpdateCatalogImageRequest,
  CatalogGallery,
  CatalogGalleryList,
  CatalogImage,
  CatalogImageList,
  CreateCatalogGalleryRequest,
  CreateCatalogImageRequest,
  ImageGallerySnapshot,
  UpdateCatalogGalleryRequest,
  UpdateCatalogImageRequest,
};

export const createCatalogImage = (
  libraryId: string,
  body: CreateCatalogImageRequest
): Promise<CatalogImage> =>
  callVelvetSdk(() => sdkCreateCatalogImage({ path: { libraryId }, body, throwOnError: true }));

export const listCatalogImages = (
  libraryId: string,
  cursor?: string | null,
  signal?: AbortSignal,
  blocks?: SentExclusions
): Promise<CatalogImageList> =>
  callVelvetSdk(() =>
    sdkListCatalogImages({
      path: { libraryId },
      query: { limit: 100, ...(cursor ? { cursor } : {}), ...blocks },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const getCatalogImage = (
  libraryId: string,
  imageId: string,
  signal?: AbortSignal,
  blocks?: SentExclusions
): Promise<CatalogImage> =>
  callVelvetSdk(() =>
    sdkGetCatalogImage({
      path: { libraryId, imageId },
      query: blocks,
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const updateCatalogImage = (
  libraryId: string,
  imageId: string,
  body: UpdateCatalogImageRequest
): Promise<CatalogImage> =>
  callVelvetSdk(() =>
    sdkUpdateCatalogImage({ path: { libraryId, imageId }, body, throwOnError: true })
  );

export const bulkUpdateCatalogImages = (
  libraryId: string,
  body: BulkUpdateCatalogImageRequest
): Promise<void> =>
  callVelvetSdk(() =>
    sdkBulkUpdateCatalogImages({ path: { libraryId }, body, throwOnError: true })
  );

export const deleteCatalogImage = (
  libraryId: string,
  imageId: string,
  force = false
): Promise<void> =>
  callVelvetSdk(() =>
    sdkDeleteCatalogImage({ path: { libraryId, imageId }, query: { force }, throwOnError: true })
  );

export const exportImageGalleryCatalog = (libraryId: string): Promise<ImageGallerySnapshot> =>
  callVelvetSdk(() => sdkExportImageGalleryCatalog({ path: { libraryId }, throwOnError: true }));

export const importImageGalleryCatalog = (
  libraryId: string,
  body: ImageGallerySnapshot
): Promise<void> =>
  callVelvetSdk(() =>
    sdkImportImageGalleryCatalog({ path: { libraryId }, body, throwOnError: true })
  );

export const listCatalogGalleries = (
  libraryId: string,
  cursor?: string | null,
  signal?: AbortSignal,
  entityId?: string,
  blocks?: SentExclusions
): Promise<CatalogGalleryList> =>
  callVelvetSdk(() =>
    sdkListCatalogGalleries({
      path: { libraryId },
      query: {
        limit: 100,
        ...(cursor ? { cursor } : {}),
        ...(entityId ? { entityId } : {}),
        ...blocks,
      },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const getCatalogGallery = (
  libraryId: string,
  galleryId: string,
  signal?: AbortSignal,
  blocks?: SentExclusions
): Promise<CatalogGallery> =>
  callVelvetSdk(() =>
    sdkGetCatalogGallery({
      path: { libraryId, galleryId },
      query: blocks,
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const createCatalogGallery = (
  libraryId: string,
  body: CreateCatalogGalleryRequest
): Promise<CatalogGallery> =>
  callVelvetSdk(() => sdkCreateCatalogGallery({ path: { libraryId }, body, throwOnError: true }));

export const updateCatalogGallery = (
  libraryId: string,
  galleryId: string,
  body: UpdateCatalogGalleryRequest
): Promise<CatalogGallery> =>
  callVelvetSdk(() =>
    sdkUpdateCatalogGallery({ path: { libraryId, galleryId }, body, throwOnError: true })
  );

export const bulkUpdateCatalogGalleries = (
  libraryId: string,
  body: BulkUpdateCatalogGalleryRequest
): Promise<void> =>
  callVelvetSdk(() =>
    sdkBulkUpdateCatalogGalleries({ path: { libraryId }, body, throwOnError: true })
  );

export const deleteCatalogGallery = (libraryId: string, galleryId: string): Promise<void> =>
  callVelvetSdk(() =>
    sdkDeleteCatalogGallery({ path: { libraryId, galleryId }, throwOnError: true })
  );
