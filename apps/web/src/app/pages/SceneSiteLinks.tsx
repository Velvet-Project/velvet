import React, { useState } from 'react';
import { GlobeAltIcon } from '@heroicons/react/24/outline';

const sceneSiteIcons: Record<string, string> = {
  'ftvgirls.com': '/site-icons/ftvgirls.jpg',
  'indexxx.com': '/site-icons/indexxx.png',
  'thenude.com': '/site-icons/thenude.png',
  'theporndb.net': '/site-icons/theporndb.net.ico',
  'data18.com': '/site-icons/data18.com.ico',
  'tuxly.com': '/site-icons/tuxly.com.ico',
  'lovehairy.com': '/site-icons/lovehairy.com.png',
};

function sceneSiteLinks(urls: URL[]) {
  const groups = new Map<string, URL[]>();
  for (const url of urls) {
    const host = url.hostname.replace(/^www\./, '');
    const group = groups.get(host) ?? [];
    group.push(url);
    groups.set(host, group);
  }
  return Array.from(groups.values(), (group) => {
    const paths = group.map((url) => url.pathname.split('/').filter(Boolean)[0]);
    const distinct = paths.every(Boolean) && new Set(paths).size === group.length;
    return group.map(({ href }, index) => ({
      href,
      suffix: group.length === 1 ? '' : distinct ? '/' + paths[index] : ' (' + (index + 1) + ')',
    }));
  }).flat();
}

const SceneSiteLink: React.FC<{ href: string; suffix: string }> = ({ href, suffix }) => {
  const [iconFailed, setIconFailed] = useState(false);
  const host = new URL(href).hostname.replace(/^www\./, '');
  const iconHost = Object.keys(sceneSiteIcons).find(
    (domain) => host === domain || host.endsWith(`.${domain}`)
  );
  const icon = iconHost ? sceneSiteIcons[iconHost] : undefined;
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      title={href}
      aria-label={host + suffix}
      className="scene-site-link inline-flex min-h-11 min-w-11 max-w-full items-center justify-center gap-2 rounded-sm text-crimson-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
    >
      {icon && !iconFailed ? (
        <img
          src={icon}
          alt=""
          width={16}
          height={16}
          loading="lazy"
          className="h-4 w-4 shrink-0 object-contain"
          onError={() => setIconFailed(true)}
        />
      ) : (
        <GlobeAltIcon className="h-4 w-4 shrink-0" aria-hidden="true" />
      )}
      <span className="truncate">{host + suffix}</span>
    </a>
  );
};

export default function SceneSiteLinks({ urls }: { urls: URL[] }) {
  return (
    <>
      {sceneSiteLinks(urls).map(({ href, suffix }) => (
        <SceneSiteLink key={href} href={href} suffix={suffix} />
      ))}
    </>
  );
}
