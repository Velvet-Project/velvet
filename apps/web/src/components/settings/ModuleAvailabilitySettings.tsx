import { ChevronRightIcon } from '@heroicons/react/24/outline';
import React from 'react';
import { Link } from '@tanstack/react-router';
import { useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';

import { useSessionAuth } from '../../app/context/SessionAuthProvider';
import { hasAdminAccess } from '../../platform/admin/access';
import { pluginAvailabilityQueryOptions } from '../../platform/query/pluginAvailabilityQueryOptions';
import type { UserDataCapabilities } from '../../platform/velvet/generated';
import { userDataStatusQueryOptions } from '../../platform/velvet/userDataCapability';

const getRuntimeLabel = (state: string): string => {
  if (state === 'active') return t`Active`;
  if (state === 'degraded') return t`Degraded`;
  if (state === 'disabled') return t`Disabled`;
  return t`Unavailable`;
};

/** What Core's user-data serves this account, in plain words. */
const getUserDataFeatures = (status: UserDataCapabilities): string[] => [
  t`Watch history and resume positions`,
  t`Favorites`,
  ...(status.savedSearchesAvailable ? [t`Saved searches`] : []),
  ...(status.clipsAvailable ? [t`Saved moments`] : []),
];

/** Why Core's user-data is not available, from the flags Core reports. */
const getUserDataUnavailableReason = (status: UserDataCapabilities | null | undefined): string =>
  status?.enabled
    ? t`User data is turned on, but the server isn't storing it.`
    : t`An administrator hasn't turned on user data.`;

/**
 * What this account gets from Velvet's modules. User data comes from Core's extension runtime
 * (system info `userData`, the same capabilities saved searches and clips read). The Web
 * server's own legacy plugin runtime, off by default, shows its state only when an operator turned
 * it on. Administrators get a link to the extensions Core runs, where packages are listed.
 */
const ModuleAvailabilitySettings: React.FC = () => {
  const { user } = useSessionAuth();
  const userData = useQuery(userDataStatusQueryOptions());
  const legacyRuntime = useQuery(pluginAvailabilityQueryOptions());
  const userDataStatus = userData.data;
  const userDataActive = userDataStatus?.available === true;

  return (
    <section className="space-y-2">
      <h3 className="px-1 text-sm font-medium text-pearl-300">{t`Modules`}</h3>
      <div className="divide-y divide-noir-700 rounded-lg border border-noir-700 bg-noir-850 px-4">
        {userData.isLoading ? (
          <p className="py-4 text-sm text-pearl-500" role="status">
            {t`Checking module availability...`}
          </p>
        ) : (
          <div className="space-y-2 py-3">
            <div className="flex min-h-[44px] items-center justify-between gap-4">
              <span className="text-sm text-pearl-200">{t`User data`}</span>
              <span
                className={`text-sm ${userDataActive ? 'font-medium text-pearl-300' : 'text-pearl-400'}`}
              >
                {userDataActive ? t`Active` : t`Unavailable`}
              </span>
            </div>
            {userDataActive && userDataStatus ? (
              <div>
                <p className="text-xs text-pearl-500">{t`Available to you`}</p>
                <ul className="mt-1 list-disc space-y-0.5 ps-5 text-xs text-pearl-400">
                  {getUserDataFeatures(userDataStatus).map((feature) => (
                    <li key={feature}>{feature}</li>
                  ))}
                </ul>
              </div>
            ) : (
              <p className="text-xs text-pearl-500">
                {userData.isError
                  ? t`Velvet couldn't check user data with the server.`
                  : getUserDataUnavailableReason(userDataStatus)}
              </p>
            )}
          </div>
        )}

        {legacyRuntime.data?.enabled ? (
          <div className="flex min-h-[44px] items-center justify-between gap-4 py-3">
            <span className="text-sm text-pearl-200">{t`Legacy Web server plugins`}</span>
            <span className="text-sm font-medium text-pearl-300">
              {getRuntimeLabel(legacyRuntime.data.state)}
            </span>
          </div>
        ) : null}

        {hasAdminAccess(user) ? (
          <div className="py-2">
            <Link
              to="/admin"
              hash="plugins"
              className="flex min-h-[44px] items-center justify-between gap-3 text-sm text-pearl-200 transition-colors hover:text-pearl-50 focus-visible:outline focus-visible:outline-2 focus-visible:outline-crimson-400"
            >
              <span>{t`Manage plugins in Administration`}</span>
              <ChevronRightIcon aria-hidden="true" className="h-4 w-4 text-pearl-500 rtl:-scale-x-100" />
            </Link>
          </div>
        ) : null}
      </div>
    </section>
  );
};

export default ModuleAvailabilitySettings;
