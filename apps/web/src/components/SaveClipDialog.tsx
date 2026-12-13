import React, { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';

import ModalDialogShell from './ModalDialogShell';
import { useAppLocale } from '../i18n/LinguiAppProvider';
import {
  defaultClipName,
  formatClipRange,
  isValidClipName,
  type ClipRange,
} from '../modules/clips/clipRange';
import { useSaveClip } from '../platform/query/clipQueryOptions';
import { collectionLimit } from '../platform/velvet/collectionLimit';

interface SaveClipDialogProps {
  sceneId: string;
  sceneTitle: string;
  /** The A-B loop's range to save; the dialog is open while it is set. */
  range: ClipRange | null;
  onClose: () => void;
}

/**
 * Saves the player's A-B loop as a clip. The name starts as the scene title and the
 * range, "Beach day 12:34–13:10", and the person can change it before saving.
 */
const SaveClipDialog: React.FC<SaveClipDialogProps> = ({ sceneId, sceneTitle, range, onClose }) => {
  useAppLocale();
  const save = useSaveClip();
  const [name, setName] = useState('');
  const [openedFor, setOpenedFor] = useState<ClipRange | null>(null);
  // Each new range opens with its own default name.
  if (range !== openedFor) {
    setOpenedFor(range);
    if (range) setName(defaultClipName(sceneTitle, range));
    save.reset();
  }
  const trimmed = name.trim();
  const nameValid = isValidClipName(name);
  const limit = collectionLimit(save.error, 'clip_limit_reached');
  const close = () => {
    if (save.isPending) return;
    save.reset();
    onClose();
  };

  return (
    <ModalDialogShell
      native
      isOpen={range !== null}
      title={t`Save clip`}
      subtitle={range ? formatClipRange(range) : undefined}
      closeLabel={t`Close save clip`}
      closeDisabled={save.isPending}
      onClose={close}
      maxWidthClass="max-w-lg"
    >
      <form
        className="px-4 py-5 sm:px-6"
        onSubmit={(event) => {
          event.preventDefault();
          if (!range || !nameValid || save.isPending || save.isSuccess) return;
          save.mutate({ sceneId, startMs: range.startMs, endMs: range.endMs, name: trimmed });
        }}
      >
        <label className="block text-sm text-pearl-200">
          {t`Name`}
          <input
            value={name}
            onChange={(event) => setName(event.target.value)}
            disabled={save.isPending || save.isSuccess}
            aria-invalid={trimmed !== '' && !nameValid}
            autoFocus
            className="mt-2 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 focus-visible:ring-2 focus-visible:ring-crimson-400"
          />
        </label>
        {trimmed !== '' && !nameValid && (
          <p className="mt-2 text-xs text-crimson-300">{t`This name is too long.`}</p>
        )}
        {save.isError && (
          <p role="alert" className="mt-4 text-sm text-crimson-300">
            {limit !== undefined
              ? t`You already have ${limit} clips, the most an account can keep. Delete one in My Collection to save this one.`
              : t`The clip could not be saved. Try again.`}
          </p>
        )}
        {save.isSuccess && (
          <p role="status" className="mt-4 text-sm text-emerald-300">
            {t`Clip saved.`}{' '}
            <Link to="/collection" className="text-pearl-100 underline underline-offset-4">
              {t`Open My Collection`}
            </Link>
          </p>
        )}
        <div className="mt-5 flex justify-end gap-2">
          {save.isSuccess ? (
            <button
              type="button"
              onClick={close}
              className="min-h-[44px] rounded-md bg-crimson-600 px-4 text-sm font-medium text-pearl-50 hover:bg-crimson-500 focus-visible:ring-2 focus-visible:ring-crimson-300"
            >
              {t`Done`}
            </button>
          ) : (
            <button
              type="submit"
              disabled={!nameValid || save.isPending}
              className="min-h-[44px] rounded-md bg-crimson-600 px-4 text-sm font-medium text-pearl-50 hover:bg-crimson-500 focus-visible:ring-2 focus-visible:ring-crimson-300 disabled:opacity-50"
            >
              {save.isPending ? t`Saving…` : t`Save`}
            </button>
          )}
        </div>
      </form>
    </ModalDialogShell>
  );
};

export default SaveClipDialog;
