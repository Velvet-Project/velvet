import { t } from '@lingui/core/macro';

import type { BackOrigin } from './backOriginTitles';

/** "Back to …" for the page a person came from. */
export const backOriginLabel = ({ pathname, title }: BackOrigin): string => {
  if (title && /^\/(scene|film|performer|studio|playlist)\/[^/]+$/.test(pathname)) {
    return t`Back to ${title}`;
  }
  switch (pathname) {
    case '/':
      return t`Back to Home`;
    case '/films':
      return t`Back to films`;
    case '/scenes':
      return t`Back to scenes`;
    case '/search':
      return t`Back to search`;
    case '/collection':
      return t`Back to My Collection`;
    case '/favorites':
      return t`Back to favorites`;
    case '/performers':
      return t`Back to performers`;
    case '/studios':
      return t`Back to studios`;
    case '/tags':
      return t`Back to tags`;
    case '/categories':
      return t`Back to categories`;
    case '/galleries':
      return t`Back to galleries`;
    case '/images':
      return t`Back to images`;
    case '/releases':
      return t`Back to releases`;
    case '/playlists':
      return t`Back to Lists`;
  }
  if (/^\/film\/[^/]+$/.test(pathname)) return t`Back to film`;
  if (/^\/scene\/[^/]+$/.test(pathname)) return t`Back to scene`;
  if (/^\/performer\/[^/]+$/.test(pathname)) return t`Back to performer`;
  if (/^\/studio\/[^/]+$/.test(pathname)) return t`Back to studio`;
  if (/^\/playlist\/[^/]+$/.test(pathname)) return t`Back to list`;
  return t`Back`;
};
