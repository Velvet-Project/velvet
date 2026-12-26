import React from 'react';
import { t } from '@lingui/core/macro';

import {
  EXCLUDED_ENTITY_LIMITS,
  type ExcludedEntity,
  type ExcludedEntityType,
} from '../platform/settings/entityExclusions';

interface BlockLimitNoteProps {
  type: ExcludedEntityType;
  /** The type in the viewer's language, such as "Performers". */
  label: string;
  blocked: ExcludedEntity[];
}

/** Says that no more of a type can be blocked, and which blocks beyond the limit do not work. */
const BlockLimitNote: React.FC<BlockLimitNoteProps> = ({ type, label, blocked }) => {
  const max = EXCLUDED_ENTITY_LIMITS[type];
  const count = blocked.length;
  if (count < max) return null;
  const idle = blocked
    .slice(max)
    .map((entity) => entity.name)
    .join(', ');
  return (
    <p role="status" className="text-xs text-pearl-300">
      {idle
        ? t`${label}: ${count} blocked, but only the first ${max} work on Scenes and in search. Not working: ${idle}. Unblock some you no longer need.`
        : t`${label}: you can block up to ${max}. Unblock one to block another.`}
    </p>
  );
};

export default BlockLimitNote;
