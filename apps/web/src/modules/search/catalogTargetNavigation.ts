import { titleRoute } from '../../platform/router/titleRoute';
import type { CatalogDiscoveryTarget } from '../../platform/velvet/generated';

export const catalogTargetHref = (
  target: CatalogDiscoveryTarget,
  libraryId?: string,
  contentType?: string
): string => {
  const id = encodeURIComponent(target.entityId);
  const library = libraryId ? `&library=${encodeURIComponent(libraryId)}` : '';
  switch (target.entityKind) {
    case 'scene':
      return titleRoute(contentType).replace('$id', id);
    // Performers, studios and tags open where the typeahead opens them; an entity ID names its
    // library, the scene list needs it.
    case 'performer':
      return `/performer/${id}`;
    case 'studio':
      return `/studio/${id}`;
    case 'tag':
      return `/scenes?tags=${id}${library}`;
    case 'group':
    case 'marker':
    case 'file':
    case 'folder':
      return `/search?tab=${target.entityKind}&targetId=${id}${library}`;
    case 'image':
      return `/images?image=${id}${library}`;
    case 'gallery':
      return `/galleries?gallery=${id}${library}`;
  }
};
