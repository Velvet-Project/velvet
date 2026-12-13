import { useSharedMediaQuery } from './useSharedMediaQuery';

export { useSharedMediaQuery as useMediaQuery };
export const useIsMobile = () => useSharedMediaQuery('(max-width: 767px)');
