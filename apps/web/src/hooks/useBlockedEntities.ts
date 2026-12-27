import { useSentExclusions } from './useSentExclusions';

/** What the viewer blocked of one kind, as that kind's directory reads send it. */
export const useBlockedEntities = (
  kind: 'performer' | 'studio' | 'tag'
): { excludeEntityId?: string[] } => {
  const blocks = useSentExclusions();
  const excludeEntityId = {
    performer: blocks.excludePerformerId,
    studio: blocks.excludeStudioId,
    tag: blocks.excludeTagId,
  }[kind];
  return excludeEntityId ? { excludeEntityId } : {};
};
