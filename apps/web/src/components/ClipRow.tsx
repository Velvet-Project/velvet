import { PencilIcon, TrashIcon } from '@heroicons/react/24/outline';
import { useCardMenu } from './useCardMenu';
import React, { useState } from 'react';
import { t } from '@lingui/core/macro';

import ClipThumbnail from './ClipThumbnail';
import { formatClipRange, isValidClipName } from '../modules/clips/clipRange';
import { useDeleteClip, useRenameClip } from '../platform/query/clipQueryOptions';
import type { Clip } from '../platform/velvet/clipsSdk';

const actionClass =
  'min-h-[44px] rounded-md px-3 text-sm text-pearl-300 hover:bg-noir-800 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';

interface ClipRowProps {
  clip: Clip;
  onOpen: (clip: Clip) => void;
}

/**
 * One saved clip: open plays it, rename stores it again, delete asks first. Its
 * thumbnail, the frame at its start, stays in place while the name is edited.
 */
const ClipRow: React.FC<ClipRowProps> = ({ clip, onOpen }) => {
  const menu = useCardMenu();
  const rename = useRenameClip();
  const remove = useDeleteClip();
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState(clip.name);
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const clipName = clip.name;
  const trimmed = name.trim();
  const nameValid = isValidClipName(name);

  return (
    <li className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3 py-2 transition-colors hover:bg-noir-800">
      <ClipThumbnail clip={clip} />
      {editing ? (
        <form
          className="flex min-w-0 flex-1 flex-wrap items-center gap-2"
          onSubmit={(event) => {
            event.preventDefault();
            if (!nameValid || rename.isPending) return;
            rename.mutate({ clip, name: trimmed }, { onSuccess: () => setEditing(false) });
          }}
        >
          <label className="sr-only" htmlFor={`clip-name-${clip.id}`}>
            {t`Name of ${clipName}`}
          </label>
          <input
            id={`clip-name-${clip.id}`}
            value={name}
            autoFocus
            disabled={rename.isPending}
            aria-invalid={trimmed !== '' && !nameValid}
            onChange={(event) => setName(event.target.value)}
            className="min-h-[44px] min-w-0 flex-1 rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 focus-visible:ring-2 focus-visible:ring-crimson-400"
          />
          <button type="submit" disabled={!nameValid || rename.isPending} className={actionClass}>
            {rename.isPending ? t`Saving…` : t`Save name`}
          </button>
          <button
            type="button"
            onClick={() => {
              setEditing(false);
              setName(clip.name);
              rename.reset();
            }}
            className={actionClass}
          >
            {t`Cancel`}
          </button>
          {trimmed !== '' && !nameValid && (
            <p className="basis-full text-xs text-crimson-300">{t`This name is too long.`}</p>
          )}
        </form>
      ) : (
        <button
          type="button"
          onClick={() => onOpen(clip)}
          aria-label={t`Play ${clipName}`}
          className="min-h-[44px] min-w-0 flex-1 rounded-md text-start focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
        >
          <span className="block break-words hover:text-crimson-300 media-title">
            <bdi>{clip.name}</bdi>
          </span>
          <span className="block text-xs tabular-nums text-pearl-400">{formatClipRange(clip)}</span>
        </button>
      )}
      {!editing &&
        (confirmingDelete ? (
          <div className="flex items-center gap-1">
            <span className="text-sm text-pearl-300">{t`Delete this clip?`}</span>
            <button
              type="button"
              disabled={remove.isPending}
              onClick={() => remove.mutate(clip.id)}
              className={`${actionClass} text-crimson-300`}
            >
              {remove.isPending ? t`Deleting…` : t`Delete`}
            </button>
            <button
              type="button"
              onClick={() => setConfirmingDelete(false)}
              className={actionClass}
            >
              {t`Keep`}
            </button>
          </div>
        ) : (
          menu.render(clip.id, {
            title: clipName,
            className: 'shrink-0',
            actions: [
              {
                label: t`Rename`,
                icon: PencilIcon,
                run: () => {
                  setName(clip.name);
                  setEditing(true);
                },
              },
              { label: t`Delete`, icon: TrashIcon, run: () => setConfirmingDelete(true) },
            ],
          })
        ))}
      {(rename.isError || remove.isError) && (
        <p role="alert" className="basis-full text-sm text-crimson-300">
          {rename.isError
            ? t`The clip could not be renamed. Try again.`
            : t`The clip could not be deleted. Try again.`}
        </p>
      )}
    </li>
  );
};

export default ClipRow;
