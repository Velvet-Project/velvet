import React from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { TanStackRouterTestProvider as MemoryRouter } from '../../test/TanStackRouterTestProvider';
import { describe, expect, it, vi } from 'vitest';
import MobileTabBar from '../MobileTabBar';

vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ isAuthenticated: true, logout: vi.fn(), user: null }),
}));

vi.mock('../../app/context/CollectionsProvider', () => ({
  useCollectionsAvailability: () => ({ available: true, isLoading: false }),
}));

vi.mock('../../config/runtime', () => ({
  configService: {
    getConfigSync: () => ({ VITE_DISABLE_AUTH: 'false', VITE_HIDE_LOGOUT_BUTTON: false }),
  },
}));

const renderAt = async (path: string) => {
  render(
    <MemoryRouter renderDirect initialEntries={[path]}>
      <MobileTabBar />
    </MemoryRouter>
  );
  return screen.findByRole('navigation', { name: 'Mobile navigation' });
};

describe('MobileTabBar accessibility', () => {
  it('marks only Scenes as the current page on /scenes', async () => {
    const nav = await renderAt('/scenes');

    await waitFor(() =>
      expect(within(nav).getByRole('link', { name: 'Scenes' })).toHaveAttribute(
        'aria-current',
        'page'
      )
    );
    expect(within(nav).getByRole('link', { name: 'Home' })).not.toHaveAttribute('aria-current');
  });

  it('shows Films next to Scenes and preserves the library without carrying filters', async () => {
    const nav = await renderAt('/films?library=archive&tags=example');
    const films = within(nav).getByRole('link', { name: 'Films' });
    const scenes = within(nav).getByRole('link', { name: 'Scenes' });
    await waitFor(() => expect(films).toHaveAttribute('aria-current', 'page'));
    expect(scenes).toHaveAttribute('href', '/scenes?library=archive');
    expect(scenes).not.toHaveAttribute('aria-current');
  });

  it('marks Home as the current page on /', async () => {
    const nav = await renderAt('/');

    await waitFor(() =>
      expect(within(nav).getByRole('link', { name: 'Home' })).toHaveAttribute(
        'aria-current',
        'page'
      )
    );
    expect(within(nav).getByRole('link', { name: 'Scenes' })).not.toHaveAttribute('aria-current');
  });

  it('uses at least 12px labels and keeps the full collection name accessible', async () => {
    const nav = await renderAt('/');

    expect(nav.querySelector('.text-\\[10px\\]')).toBeNull();
    expect(within(nav).getByRole('link', { name: 'My Collection' })).toBeInTheDocument();
  });

  it('moves focus into the More sheet, traps it, and returns it on Escape', async () => {
    const nav = await renderAt('/');
    const more = within(nav).getByRole('button', { name: 'More navigation options' });
    more.focus();
    fireEvent.click(more);

    const sheet = await screen.findByRole('dialog', { name: 'More navigation' });
    const links = within(sheet).getAllByRole('link');
    await waitFor(() => expect(links[0]).toHaveFocus());

    const logout = within(sheet).getByRole('button', { name: 'Log Out' });
    logout.focus();
    fireEvent.keyDown(logout, { key: 'Tab' });
    expect(links[0]).toHaveFocus();

    fireEvent.keyDown(links[0], { key: 'Escape' });
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
    expect(more).toHaveFocus();
    expect(more).toHaveAttribute('aria-expanded', 'false');
  });

  it('still closes the More sheet from the backdrop', async () => {
    const nav = await renderAt('/');
    fireEvent.click(within(nav).getByRole('button', { name: 'More navigation options' }));
    await screen.findByRole('dialog', { name: 'More navigation' });

    const backdrop = nav.previousElementSibling as HTMLElement;
    fireEvent.click(backdrop);

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument());
  });
});
