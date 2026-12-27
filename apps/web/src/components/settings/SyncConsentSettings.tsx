import React, { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import { useSessionAuth } from '../../app/context/SessionAuthProvider';
import { publishAccountChange } from '../../modules/user-data/accountBuckets';
import { accountPin } from '../../platform/query/accountSubject';
import {
  changeSyncConsent,
  userDataStatusQueryOptions,
} from '../../platform/velvet/userDataCapability';

export default function SyncConsentSettings() {
  const { user } = useSessionAuth();
  const pin = accountPin(user);
  const status = useQuery(userDataStatusQueryOptions());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [confirmPin, setConfirmPin] = useState<string | null>(null);
  if (!pin || !status.data?.syncOffered || status.data.syncPin !== pin) return null;
  const enabled = status.data.available;
  const save = async (next: boolean, erase = false) => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      const reply = await changeSyncConsent(pin, next, erase);
      if (reply.accountPin !== pin || reply.enabled !== next) throw new Error('Account changed');
      // Restart all data consumers together, including the offline journal.
      publishAccountChange();
      window.location.reload();
    } catch {
      setBusy(false);
      setError(
        erase
          ? t`Erasure could not be confirmed. Sync may already be off. Check this account and try erasing again.`
          : t`Could not confirm the change. Check your account and try again.`
      );
      void status.refetch();
    }
  };
  const base =
    'min-h-11 rounded-lg border border-noir-600 px-3 py-2 text-sm font-medium text-pearl-100 focus-visible:outline focus-visible:outline-2 focus-visible:outline-crimson-400';
  const button = `${base} hover:bg-noir-700 disabled:opacity-50`;
  // Its own hover and disabled styles, so it never looks like the other buttons.
  const eraseButton = `${base} bg-crimson-700 hover:bg-crimson-600 focus-visible:outline-offset-2 disabled:opacity-70`;
  return (
    <section
      aria-labelledby="personal-sync-title"
      aria-busy={busy}
      className="space-y-3 rounded-lg border border-noir-700 bg-noir-850 p-4"
    >
      <h3
        id="personal-sync-title"
        className="font-medium text-pearl-100"
      >{t`Sync across devices`}</h3>
      <p className="text-sm text-pearl-300">
        {enabled
          ? t`Sync is on for this account. Turning it off stops sync on all devices and keeps the encrypted server copy. You can erase it while the server offers sync.`
          : t`Sync is off. Turn it on to use the same history, favorites, saved searches, playlists, settings and resume positions wherever you sign in. Any earlier server data will become visible again.`}
      </p>
      <p className="text-sm text-pearl-400">{t`Velvet encrypts synced data on this server. Someone who controls the running server could still read it.`}</p>
      {confirmPin === pin ? (
        <div className="space-y-3">
          <p className="text-sm text-pearl-100">{t`Turn off sync and erase all your personal data stored by this plugin on the server? This cannot be undone. Existing backups and local copies may remain.`}</p>
          <div className="flex flex-wrap gap-2">
            <button
              type="button"
              className={button}
              disabled={busy}
              onClick={() => setConfirmPin(null)}
            >{t`Cancel`}</button>
            <button
              type="button"
              className={eraseButton}
              disabled={busy}
              onClick={() => void save(false, true)}
            >{t`Turn off sync and erase`}</button>
          </div>
        </div>
      ) : (
        <div className="flex flex-wrap gap-2">
          <button
            type="button"
            disabled={busy}
            className={button}
            onClick={() => void save(!enabled)}
          >
            {enabled ? t`Turn off sync` : t`Enable sync`}
          </button>
          <button
            type="button"
            disabled={busy}
            className={button}
            onClick={() => setConfirmPin(pin)}
          >{t`Erase server data…`}</button>
        </div>
      )}
      {error && (
        <p
          role="alert"
          className="text-sm text-red-300"
        >{error}</p>
      )}
    </section>
  );
}
