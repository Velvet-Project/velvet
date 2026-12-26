import InternalLink from '../../../platform/router/InternalLink';
import React from 'react';
import { t } from '@lingui/core/macro';

// Viewers only need to know where their details live. Setup belongs to administrators.
const UserDataUnavailableNotice: React.FC<{ isAdmin: boolean }> = ({ isAdmin }) => (
  <p
    role="status"
    className="mb-6 rounded-lg border border-noir-700 bg-noir-900 px-4 py-3 text-sm text-pearl-400"
  >
    {isAdmin ? (
      <>
        {t`Continue watching and favorites are not synced to the server.`}
        <span className="mt-2 block">
          {t`Install and enable the user-data plugin in`}{' '}
          <InternalLink
            href="/admin#plugins"
            className="underline focus-visible:outline focus-visible:outline-2"
          >
            {t`Admin → Plugins`}
          </InternalLink>
          .
        </span>
      </>
    ) : (
      t`Favorites and history are stored locally on your device.`
    )}
  </p>
);
export default UserDataUnavailableNotice;
