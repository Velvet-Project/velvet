import React from 'react';
import { t } from '@lingui/core/macro';

import {
  EXCLUDED_ENTITY_LIMITS,
  type ExcludedEntity,
  type ExcludedEntityType,
} from '../platform/settings/entityExclusions';

/** Blocks named as not working; a longer list ends in how many more there are. */
const MAX_NAMES = 10;

interface BlockLimitNoteProps {
  type: ExcludedEntityType;
  /** The type in the viewer's language, such as "Performers". */
  label: string;
  blocked: ExcludedEntity[];
}

/**
 * Says that no more of a type can be blocked, and which blocks beyond the limit do not work.
 * The input it explains names it, `block-limit-<type>`, in `aria-describedby`.
 */
const BlockLimitNote: React.FC<BlockLimitNoteProps> = ({ type, label, blocked }) => {
  const max = EXCLUDED_ENTITY_LIMITS[type];
  const count = blocked.length;
  const more = count - max - MAX_NAMES;
  const idle =
    blocked
      .slice(max, max + MAX_NAMES)
      .map((entity) => entity.name)
      .join(', ') + (more > 0 ? `… (+${more})` : '');
  // Always mounted, so that a screen reader announces the text when it appears.
  return (
    <p id={`block-limit-${type}`} role="status" className="text-xs text-pearl-300 empty:absolute">
      {count < max
        ? null
        : idle
          ? t`${label}: ${count} blocked, but only the first ${max} work on Scenes, Images, Galleries, Performers, Studios, Categories and in search. Not working there: ${idle}. Unblock some you no longer need.`
          : t`${label}: you can block up to ${max}. Unblock one to block another.`}
    </p>
  );
};

export default BlockLimitNote;
