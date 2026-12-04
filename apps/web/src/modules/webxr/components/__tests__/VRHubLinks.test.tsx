import React from 'react';
import { render, screen } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';

const app = vi.hoisted(() => ({
  current: { slug: 'vr-hub', name: 'VR Hub', contract: 'webxr-player-v1', apiVersion: '1' } as {
    slug: string;
  } | null,
}));
vi.mock('../../hooks/useVRHubApp', () => ({
  useVRHubEligible: () => true,
  useVRHubApp: () => app.current,
  vrHubHref: (slug: string) => `/apps/${encodeURIComponent(slug)}/`,
  vrHubSceneHref: (slug: string, id: string) =>
    `/apps/${encodeURIComponent(slug)}/?scene=${encodeURIComponent(id)}`,
}));

import OpenVRHubLink from '../OpenVRHubLink';
import PlayInVRHubLink from '../PlayInVRHubLink';

afterEach(() => {
  app.current = { slug: 'vr-hub' };
});

it('links Open VR Hub to the app', () => {
  render(<OpenVRHubLink />);
  expect(screen.getByRole('link', { name: 'Open VR Hub' }).getAttribute('href')).toBe(
    '/apps/vr-hub/'
  );
});

it('links Play in VR Hub to the scene', () => {
  render(<PlayInVRHubLink sceneId="s 1" />);
  expect(screen.getByRole('link', { name: 'Play in VR Hub' }).getAttribute('href')).toBe(
    '/apps/vr-hub/?scene=s%201'
  );
});

it('renders nothing without an app', () => {
  app.current = null;
  const { container } = render(
    <>
      <OpenVRHubLink />
      <PlayInVRHubLink sceneId="s1" />
    </>
  );
  expect(container).toBeEmptyDOMElement();
});
