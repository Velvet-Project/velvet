import type { LibrarySourceContentType } from './librarySourcesApi';

// Match Server's suggestSourceType locally so typing a path never sends partial
// directory names to the server. Only the resolved settings are saved.
export function locationDefaults(locator: string): {
  contentType: LibrarySourceContentType;
  vrLibrary: boolean;
} {
  const parts: string[] = [];
  for (const part of locator.trim().toLowerCase().replaceAll('\\', '/').split('/')) {
    if (part === '..') parts.pop();
    else if (part && part !== '.') parts.push(part);
  }
  if (parts[0] === 'media') {
    switch (parts[1]) {
      case 'movies':
        return { contentType: 'film', vrLibrary: false };
      case 'scenes':
        return { contentType: 'scene', vrLibrary: false };
      case 'vr':
        return { contentType: 'scene', vrLibrary: true };
    }
  }
  const types = new Set<LibrarySourceContentType>();
  for (const part of parts) {
    if (['movie', 'movies', 'film', 'films'].includes(part)) types.add('film');
    if (['scene', 'scenes'].includes(part)) types.add('scene');
    if (['gallery', 'galleries'].includes(part)) types.add('gallery');
  }
  const contentType = types.size === 1 ? [...types][0] : 'mixed';
  return { contentType, vrLibrary: parts.includes('vr') && contentType !== 'gallery' };
}
