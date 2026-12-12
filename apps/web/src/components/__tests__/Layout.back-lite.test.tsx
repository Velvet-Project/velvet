import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { useNavigate, useRouter, useRouterState } from '@tanstack/react-router';
import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import Layout from '../Layout';
import { saveBrowseBackLitePosition } from '../../utils/browseBackLite';

const storageState: Record<string, string> = {};
const storageMock = {
  getItem: vi.fn((key: string) => (key in storageState ? storageState[key] : null)),
  setItem: vi.fn((key: string, value: string) => {
    storageState[key] = value;
  }),
  removeItem: vi.fn((key: string) => {
    delete storageState[key];
  }),
  clear: vi.fn(() => {
    Object.keys(storageState).forEach((key) => delete storageState[key]);
  }),
};

vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    isAuthenticated: false,
    logout: vi.fn(),
  }),
}));

vi.mock('../PillNav', () => ({ default: () => <div data-testid="pill-nav" /> }));
vi.mock('../ContentCategoryDropdown', () => ({
  default: () => <div data-testid="content-category-dropdown" />,
}));
vi.mock('../VideoTypeDropdown', () => ({
  default: () => <div data-testid="video-type-dropdown" />,
}));
vi.mock('../SurfaceSwitcher', () => ({ default: () => <div data-testid="surface-switcher" /> }));
vi.mock('../QuickSettingsDropdown', () => ({
  default: () => <div data-testid="quick-settings-dropdown" />,
}));
vi.mock('../MobileTabBar', () => ({ default: () => <div data-testid="mobile-tab-bar" /> }));
vi.mock('../UnifiedSearch', () => ({ default: () => <div data-testid="unified-search" /> }));
vi.mock('../PersistentMiniPlayerOverlay', () => ({ default: () => null }));
vi.mock('../../platform/velvet/catalogVisibility', async (original) => ({
  ...(await original<typeof import('../../platform/velvet/catalogVisibility')>()),
  useCatalogVisibility: () => ({ scenes: true, films: true }),
}));
vi.mock('../../platform/velvet/serverName', () => ({
  useServerDisplayName: (brandName: string) => brandName,
}));
vi.mock('../../config/runtime', () => ({
  configService: {
    getConfigSync: () => ({
      VITE_APP_NAME: 'STASH',
      VITE_CUSTOM_APP_NAME: '',
      VITE_DISABLE_AUTH: 'false',
      VITE_HIDE_LOGOUT_BUTTON: false,
    }),
  },
}));

const BrowsePage: React.FC = () => {
  const navigate = useNavigate();

  return (
    <div>
      <h1>Browse Page</h1>
      <button onClick={() => navigate({ to: '/scene/$id', params: { id: 'scene-1' } })}>
        Open detail
      </button>
      <div style={{ height: '2000px' }}>Long browse content</div>
    </div>
  );
};

const DetailPage: React.FC = () => {
  const router = useRouter();

  return (
    <div>
      <h1>Detail Page</h1>
      <button onClick={() => router.history.back()}>Go back</button>
    </div>
  );
};

const LayoutTestRoute: React.FC = () => {
  const pathname = useRouterState({ select: (state) => state.matches.at(-1)?.pathname || '/' });
  return pathname.startsWith('/scene/') ? <DetailPage /> : <BrowsePage />;
};

describe('Layout back-lite restoration', () => {
  beforeEach(() => {
    Object.defineProperty(window, 'localStorage', {
      value: storageMock,
      configurable: true,
      writable: true,
    });

    storageMock.clear();
    vi.clearAllMocks();
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    });
  });

  it('restores main-content scrollTop from localStorage on browser back and consumes it', async () => {
    render(
      <TanStackRouterTestProvider initialEntries={['/scenes']} layout={<Layout />}>
        <LayoutTestRoute />
      </TanStackRouterTestProvider>
    );

    const main = (await screen.findByRole('main')) as HTMLElement;
    main.scrollTop = 420;
    saveBrowseBackLitePosition({ pathname: '/scenes' }, main.scrollTop);

    fireEvent.click(screen.getByRole('button', { name: 'Open detail' }));
    await screen.findByText('Detail Page');

    main.scrollTop = 0;

    fireEvent.click(screen.getByRole('button', { name: 'Go back' }));
    await screen.findByText('Browse Page');

    await waitFor(() => {
      expect(main.scrollTop).toBe(420);
    });

    expect(Object.keys(storageState)).toHaveLength(0);
  });
});
