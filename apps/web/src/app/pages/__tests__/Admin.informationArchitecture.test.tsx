import React, { act, useCallback, useState } from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { AppScrollSurfaceProvider } from '../../context/AppScrollSurfaceProvider';
import Admin from '../Admin';

const sessionAuthState = vi.hoisted(() => ({
  value: {
    user: { roles: ['admin'] } as { roles: string[] } | null,
    isLoading: false,
  },
}));

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => sessionAuthState.value,
}));

vi.mock('../admin/LibrarySourcesAdmin', () => ({
  default: function LibrarySourcesFixture({
    onSelectedLibraryChange,
    view,
  }: {
    view?: string;
    onSelectedLibraryChange: (id: string) => void;
  }) {
    React.useEffect(() => onSelectedLibraryChange('library-1'), [onSelectedLibraryChange]);
    return (
      <>
        <section hidden={view === 'scan'}>
          Library setup
          <input aria-label="Source name" />
        </section>
        <section id="library-scan" hidden={view === 'library'}>
          Scan setup
        </section>
      </>
    );
  },
}));
vi.mock('../admin/MediaDevicesAdmin', () => ({
  default: () => <section aria-label="Media devices">Media devices</section>,
}));
vi.mock('../admin/AdminHeaderActions', () => ({
  default: () => (
    <div aria-label="Server actions">
      <button>Scan again</button>
      <button>Refresh metadata</button>
      <button>Refresh performer galleries</button>
    </div>
  ),
}));
vi.mock('../admin/MetadataProvidersAdmin', () => ({
  default: () => <section id="metadata-providers">Provider connections</section>,
}));
vi.mock('../admin/CatalogTransferAdmin', () => ({
  default: ({ showStashMigration = true }) => (
    <section id="catalog-transfer">
      Transfer tools{showStashMigration && <section>Migrate from Stash</section>}
    </section>
  ),
  StashImportPanel: () => <section>Migrate from Stash</section>,
}));
vi.mock('../admin/JobOperationsAdmin', () => ({
  default: () => <section id="operational-jobs">Recent activity</section>,
}));
vi.mock('../admin/PerformanceAdmin', () => ({
  default: () => <section id="performance">Journey timings</section>,
}));
vi.mock('../admin/PluginsAdmin', () => ({
  default: () => <section id="plugins">Plugin sources</section>,
}));
vi.mock('../admin/ClientPolicyAdmin', () => ({
  default: () => (
    <section id="client-policy">
      <h2>Client policy</h2>
    </section>
  ),
}));
vi.mock('../admin/PeopleIdentificationAdmin', () => ({
  default: () => (
    <section id="people-identification">
      <h2>People Identification</h2>
    </section>
  ),
}));
vi.mock('../admin/DedupeReviewAdmin', () => ({
  default: () => <section>Duplicate tools</section>,
}));
vi.mock('../admin/AssistedCurationAdmin', () => ({
  default: () => <section>Assisted tools</section>,
}));
vi.mock('../admin/GeneratedAssetsAdmin', () => ({
  default: () => <section>Asset health</section>,
}));
vi.mock('../admin/OperationsHealthAdmin', () => ({
  default: () => <section>Server health</section>,
}));

const AdminScrollSurfaceHarness: React.FC = () => {
  const [scrollElement, setScrollElement] = useState<HTMLElement | null>(null);
  const setScrollElementRef = useCallback((element: HTMLElement | null) => {
    if (element) {
      element.getBoundingClientRect = () => new DOMRect(0, 72, 1024, 600);
    }
    setScrollElement(element);
  }, []);

  return (
    <main ref={setScrollElementRef} data-testid="app-scroll-surface">
      <AppScrollSurfaceProvider scrollElement={scrollElement}>
        <Admin />
      </AppScrollSurfaceProvider>
    </main>
  );
};

describe('Admin information architecture', () => {
  beforeAll(() => {
    Element.prototype.scrollIntoView = vi.fn();
  });

  beforeEach(() => {
    sessionAuthState.value = { user: { roles: ['admin'] }, isLoading: false };
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async (request: Request) =>
          new Response(
            JSON.stringify(
              new URL(request.url).pathname.endsWith('/processing')
                ? {
                    inspections: { pending: 0, running: 0, ready: 2, failed: 0 },
                    thumbnails: { pending: 1, running: 0, ready: 1, failed: 0 },
                    failures: [],
                  }
                : new URL(request.url).pathname.endsWith('/fingerprints')
                  ? {
                      libraryId: 'library-1',
                      videos: 164339,
                      withFingerprint: 163981,
                      missing: 358,
                      queueable: 33,
                      queued: 10,
                      running: 1,
                      failed: 351,
                      failedByReason: [],
                      completedLast24Hours: 1706,
                      queueMissing: null,
                      retryFailed: null,
                    }
                  : new URL(request.url).pathname.endsWith('/performer-proposals/count')
                    ? { pending: 1234 }
                    : { items: [], nextCursor: null }
            )
          )
      )
    );
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    window.history.replaceState(null, '', '/');
  });

  it('keeps ordinary administration focused on setup and understandable activity', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/admin']}>
          <AdminScrollSurfaceHarness />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );

    const navigation = await screen.findByRole('navigation', { name: 'Administration' });
    const proposals = within(navigation).getByRole('link', { name: /Possible same performers/ });
    expect(proposals).toHaveAttribute('title', 'Possible same performers');
    expect(await within(proposals).findByLabelText('1234 waiting')).toHaveTextContent('999+');
    // The review queue is its own full-width page, for the selected library.
    await waitFor(() =>
      expect(proposals).toHaveAttribute('href', '/admin/performers/review?library=library-1')
    );
    const header = screen.getByTestId('administration-header');
    expect(header).toHaveClass('sticky', 'top-0');
    expect(header.parentElement?.parentElement).toHaveClass('pb-6');
    expect(header.parentElement?.parentElement).not.toHaveClass('py-6');
    expect(screen.queryByRole('link', { name: 'Back to library' })).toBeNull();
    expect(header).not.toContainElement(screen.getByLabelText('Server actions'));
    expect(document.getElementById('libraries')).toContainElement(
      screen.getByLabelText('Server actions')
    );
    expect(navigation).toHaveClass(
      'sticky',
      'top-[var(--admin-sticky-header-height)]',
      'lg:top-[calc(var(--admin-sticky-header-height)+1.5rem)]'
    );
    expect(screen.getByRole('button', { name: 'Scan again' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Refresh metadata' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Refresh performer galleries' })).toBeTruthy();
    expect(navigation.textContent).toContain('Library');
    expect(navigation.textContent).not.toContain('Scanning');
    expect(navigation.textContent).toContain('Processing');
    expect(navigation.textContent).toContain('Metadata providers');
    expect(navigation.textContent).toContain('Import / export');
    expect(navigation.textContent).not.toContain('Activity');
    expect(navigation.textContent).not.toContain('Advanced');

    expect(navigation.textContent).not.toContain('Catalog corrections');
    expect(navigation.textContent).not.toContain('Generated assets');
    expect(navigation.textContent).not.toContain('Storage');
    expect(screen.queryByText('Catalog administration')).toBeNull();
    expect(screen.queryByText('Storage lifecycle')).toBeNull();
    expect(screen.queryByText('Retired Stash workflows')).toBeNull();

    expect(document.getElementById('libraries')).toHaveClass('admin-section-anchor');
    expect(document.getElementById('media-processing')).toBeNull();
    fireEvent.click(within(navigation).getByRole('link', { name: 'Processing' }));
    const processing = screen.getByRole('region', { name: 'Media processing' });
    expect(document.getElementById('libraries')).not.toContainElement(processing);
    expect(within(navigation).getByRole('link', { name: 'Processing' })).toHaveAttribute(
      'href',
      '#media-processing'
    );
    expect(await screen.findByText('Thumbnails still processing')).toBeTruthy();
    const fingerprints = await screen.findByRole('region', { name: 'Fingerprints' });
    expect(await within(fingerprints).findByText('163,981')).toBeVisible();
    expect(within(fingerprints).getByRole('button', { name: 'Queue all missing' })).toBeEnabled();
    expect(within(fingerprints).getByRole('button', { name: 'Retry failed' })).toBeEnabled();
    expect(
      vi
        .mocked(fetch)
        .mock.calls.some(
          ([request]) =>
            new URL((request as Request).url).pathname ===
            '/api/v1/libraries/library-1/fingerprints'
        )
    ).toBe(true);
    expect(
      vi.mocked(fetch).mock.calls.some(([request]) => (request as Request).method === 'POST')
    ).toBe(false);
    fireEvent.click(screen.getByRole('link', { name: 'Activity' }));
    expect(screen.queryByRole('region', { name: 'Fingerprints' })).toBeNull();

    expect(screen.queryByText('Transfer tools')).toBeNull();
    fireEvent.click(within(navigation).getByRole('link', { name: 'Import / export' }));
    expect(screen.getByText('Transfer tools')).toContainElement(
      screen.getByText('Migrate from Stash')
    );
  });

  // Client policy and People Identification, once pages under Settings, are sections
  // of Administration beside Plugins: each has its entry and hash, opens from the navigation, and
  // opens from a link that names it through the router, as the old Settings addresses' redirects
  // do. About a second.
  it('opens Client policy and the People Identification settings under Plugins', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/admin']}>
          <AdminScrollSurfaceHarness />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    const navigation = await screen.findByRole('navigation', { name: 'Administration' });
    const entries = within(navigation)
      .getAllByRole('link')
      .map((link) => link.textContent);
    const plugins = entries.indexOf('Plugins');
    expect(entries[0]).toEqual('General');
    expect(entries.slice(plugins, plugins + 2)).toEqual(['Plugins', 'Client policy']);
    expect(entries).not.toContain('People Identification');
    const clientPolicy = within(navigation).getByRole('link', { name: 'Client policy' });
    fireEvent.click(clientPolicy);
    expect(await screen.findByRole('heading', { name: 'Client policy' })).toBeVisible();
    expect(clientPolicy).toHaveAttribute('aria-current', 'location');
    fireEvent.click(within(navigation).getByRole('link', { name: 'Plugins' }));
    fireEvent.click(screen.getByRole('link', { name: 'People Identification' }));
    expect(await screen.findByRole('heading', { name: 'People Identification' })).toBeVisible();
    expect(screen.queryByRole('heading', { name: 'Client policy' })).toBeNull();
  });

  it('opens the section a router link names', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/admin#people-identification']}>
          <AdminScrollSurfaceHarness />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    expect(await screen.findByRole('heading', { name: 'People Identification' })).toBeVisible();
    const navigation = screen.getByRole('navigation', { name: 'Administration' });
    expect(within(navigation).getByRole('link', { name: 'Plugins' })).toHaveAttribute(
      'aria-current',
      'location'
    );
  });

  it('marks the fragment-selected administration section as current', async () => {
    window.history.replaceState(null, '', '/admin#metadata-providers');
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/admin#metadata-providers']}>
          <Admin />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );

    expect(
      await screen.findByRole('link', { name: 'Metadata providers', current: 'location' })
    ).toBeTruthy();
    expect(Element.prototype.scrollIntoView).toHaveBeenCalledWith({
      block: 'nearest',
      inline: 'nearest',
      behavior: 'auto',
    });
    expect(screen.getByRole('link', { name: 'Library' })).not.toHaveAttribute(
      'aria-current',
      'location'
    );
  });

  it('offsets the desktop rail by the rendered sticky-header height', async () => {
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function () {
      return this.dataset.testid === 'administration-header'
        ? new DOMRect(0, 0, 1024, 196)
        : new DOMRect(0, 72, 1024, 600);
    });

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/admin']}>
          <AdminScrollSurfaceHarness />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );

    const header = await screen.findByTestId('administration-header');
    const navigation = screen.getByRole('navigation', { name: 'Administration' });
    expect(header.parentElement).toHaveStyle('--admin-sticky-header-height: 196px');
    expect(navigation).toHaveClass(
      'lg:top-[calc(var(--admin-sticky-header-height)+1.5rem)]',
      'lg:max-h-[calc(100vh-var(--admin-sticky-header-height)-2.5rem)]'
    );
  });

  it('measures the sticky header after authentication loading completes', async () => {
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function () {
      return this.dataset.testid === 'administration-header'
        ? new DOMRect(0, 0, 1024, 184)
        : new DOMRect(0, 72, 1024, 600);
    });
    sessionAuthState.value = { user: null, isLoading: true };
    const queryClient = new QueryClient();

    const view = render(
      <QueryClientProvider client={queryClient}>
        <TanStackRouterTestProvider initialEntries={['/admin']}>
          <AdminScrollSurfaceHarness />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    expect(await screen.findByRole('status')).toHaveTextContent('Loading administration…');

    await act(async () => {
      sessionAuthState.value = { user: { roles: ['admin'] }, isLoading: false };
      view.rerender(
        <QueryClientProvider client={queryClient}>
          <TanStackRouterTestProvider initialEntries={['/admin']}>
            <AdminScrollSurfaceHarness />
          </TanStackRouterTestProvider>
        </QueryClientProvider>
      );
    });

    const header = await screen.findByTestId('administration-header');
    expect(header.parentElement).toHaveStyle('--admin-sticky-header-height: 184px');
  });

  it('shows one section, retains drafts, and follows browser history', async () => {
    window.history.replaceState(null, '', '/admin#libraries');
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/admin']}>
          <AdminScrollSurfaceHarness />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    const source = await screen.findByRole('textbox', { name: 'Source name' });
    fireEvent.change(source, { target: { value: 'New location draft' } });
    expect(screen.getByText('Library setup')).toBeVisible();
    expect(screen.queryByText('Provider connections')).toBeNull();
    fireEvent.click(screen.getByRole('link', { name: 'Metadata providers' }));
    expect(await screen.findByText('Provider connections')).toBeVisible();
    expect(screen.getByText('Library setup')).not.toBeVisible();
    expect(window.location.hash).toBe('#metadata-providers');
    act(() => window.history.back());
    await waitFor(() => expect(screen.getByText('Library setup')).toBeVisible());
    expect(screen.getByRole('textbox', { name: 'Source name' })).toHaveValue('New location draft');
    expect(screen.queryByRole('link', { name: 'Scanning' })).toBeNull();
    expect(screen.getByText('Scan setup')).toBeVisible();
    expect(screen.getByText('Library setup')).toBeVisible();
  });

  it('keeps one main landmark and focuses the named content region on section change', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/admin']}>
          <AdminScrollSurfaceHarness />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );

    await screen.findByTestId('administration-header');
    expect(document.querySelectorAll('main, [role="main"]')).toHaveLength(1);
    const content = screen.getByRole('region', { name: 'Administration content' });

    fireEvent.click(screen.getByRole('link', { name: 'Metadata providers' }));
    await waitFor(() => expect(content).toHaveFocus());
    expect(content).toHaveAttribute('tabindex', '-1');
  });

  // An old #possible-same-performers link still lands somewhere useful: a pointer to the queue.
  it('points an old possible-same-performers link to the review queue page', async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/admin#possible-same-performers']}>
          <AdminScrollSurfaceHarness />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    const open = await screen.findByRole('link', { name: 'Open the review queue' });
    await waitFor(() =>
      expect(open).toHaveAttribute('href', '/admin/performers/review?library=library-1')
    );
    expect(document.getElementById('possible-same-performers')).toBeVisible();
  });
});
