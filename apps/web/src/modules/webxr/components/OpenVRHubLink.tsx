import React from 'react';
import { CubeIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { useVRHubApp, useVRHubEligible, vrHubHref } from '../hooks/useVRHubApp';

// Only this inner part queries, so desktop renders never need a query client.
const OpenVRHubAnchor: React.FC = () => {
  const app = useVRHubApp();
  if (!app) return null;
  const label = t`Open VR Hub`;
  return (
    <a
      href={vrHubHref(app.slug)}
      aria-label={label}
      className="flex min-h-[40px] min-w-[40px] items-center justify-center gap-2 rounded-lg px-2 text-pearl-400 transition-colors duration-150 hover:bg-noir-800 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
    >
      <CubeIcon className="h-5 w-5" aria-hidden="true" />
      <span className="hidden text-sm sm:inline">{label}</span>
    </a>
  );
};

const OpenVRHubLink: React.FC = () => (useVRHubEligible() ? <OpenVRHubAnchor /> : null);

export default OpenVRHubLink;
