import React, { useEffect, useLayoutEffect, useRef, useState } from 'react';
import {
  ChartBarIcon,
  CircleStackIcon,
  DocumentMagnifyingGlassIcon,
  Cog6ToothIcon,
  CpuChipIcon,
  ArrowUpTrayIcon,
  ServerIcon,
  ChatBubbleLeftEllipsisIcon,
  DeviceTabletIcon,
  ShieldCheckIcon,
  TagIcon,
  UsersIcon,
} from '@heroicons/react/24/outline';
import { useQuery } from '@tanstack/react-query';
import { Link, useLocation, useNavigate } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';

import { useSessionAuth } from '../context/SessionAuthProvider';
import { useAppScrollSurface } from '../context/AppScrollSurfaceContext';
import { hasAdminAccess } from '../../platform/admin/access';
import HomeRedirect from '../../components/HomeRedirect';
import LibrarySourcesAdmin from './admin/LibrarySourcesAdmin';
import LibraryProcessingAdmin from './admin/LibraryProcessingAdmin';
import MetadataProvidersAdmin from './admin/MetadataProvidersAdmin';
import DedupeReviewAdmin from './admin/DedupeReviewAdmin';
import JobOperationsAdmin from './admin/JobOperationsAdmin';
import AssistedCurationAdmin from './admin/AssistedCurationAdmin';
import CatalogTransferAdmin from './admin/CatalogTransferAdmin';
import AdminHeaderActions from './admin/AdminHeaderActions';
import ReviewInboxAdmin from './admin/ReviewInboxAdmin';
import GpuQuarantineAdmin from './admin/GpuQuarantineAdmin';
import { countPerformerProposals } from '../../platform/admin/performerProposalsApi';
import { queryKeys } from '../../platform/query/keys';
const PerformanceAdmin = React.lazy(() => import('./admin/PerformanceAdmin'));
const FeaturedCategoriesAdmin = React.lazy(() => import('./admin/FeaturedCategoriesAdmin'));
const MediaProcessingTools = React.lazy(() => import('./admin/MediaProcessingTools'));
const PluginsAdmin = React.lazy(() => import('./admin/PluginsAdmin'));
const ProblemReportsAdmin = React.lazy(() => import('./admin/ProblemReportsAdmin'));
// Client policy and People Identification were pages under Settings; each loads
// when its section opens, so Admin's own chunk does not grow with them.
const ClientPolicyAdmin = React.lazy(() => import('./admin/ClientPolicyAdmin'));
const MediaPlayersAdmin = React.lazy(() => import('./admin/MediaPlayersAdmin'));
const PeopleIdentificationAdmin = React.lazy(() => import('./admin/PeopleIdentificationAdmin'));
const ServerIdentityAdmin = React.lazy(() => import('./admin/ServerIdentityAdmin'));

const administrationSections = [
  { id: 'server', label: () => t`General`, icon: ServerIcon },
  { id: 'libraries', label: () => t`Library`, icon: CircleStackIcon },
  { id: 'media-processing', label: () => t`Processing`, icon: CpuChipIcon },
  {
    id: 'metadata-providers',
    label: () => t`Metadata providers`,
    icon: DocumentMagnifyingGlassIcon,
  },
  { id: 'review-inbox', label: () => t`Review inbox`, icon: DocumentMagnifyingGlassIcon },
  { id: 'possible-same-performers', label: () => t`Possible same performers`, icon: UsersIcon },
  { id: 'featured-categories', label: () => t`Featured categories`, icon: TagIcon },
  { id: 'catalog-transfer', label: () => t`Import / export`, icon: ArrowUpTrayIcon },
  { id: 'performance', label: () => t`Performance`, icon: ChartBarIcon },
  { id: 'problem-reports', label: () => t`Problem reports`, icon: ChatBubbleLeftEllipsisIcon },
  { id: 'plugins', label: () => t`Plugins`, icon: Cog6ToothIcon },
  { id: 'client-policy', label: () => t`Client policy`, icon: ShieldCheckIcon },
  { id: 'media-players', label: () => t`Media players`, icon: DeviceTabletIcon },
] as const;

const subSections = [
  { id: 'operational-jobs', parent: 'media-processing', label: () => t`Activity` },
  { id: 'people-identification', parent: 'plugins', label: () => t`People Identification` },
  { id: 'duplicate-review', parent: 'review-inbox', label: () => t`Duplicate review` },
  { id: 'assisted-curation', parent: 'review-inbox', label: () => t`Assisted curation` },
] as const;
type AdministrationSectionId =
  (typeof administrationSections)[number]['id'] | (typeof subSections)[number]['id'];

const sectionOfHash = (hash: string): AdministrationSectionId | undefined => {
  const id = hash.replace(/^#/, '');
  if (id === 'library-scan') return 'libraries';
  if (id === 'advanced') return 'duplicate-review';
  return [...administrationSections, ...subSections].some((section) => section.id === id)
    ? (id as AdministrationSectionId)
    : undefined;
};

const currentAdministrationSection = (): AdministrationSectionId => {
  if (typeof window === 'undefined') return 'libraries';
  return sectionOfHash(window.location.hash) ?? 'libraries';
};

/** The selected library's count of possible same performers, beside its navigation entry. */
function PerformerProposalBadge({ libraryId }: { libraryId: string | null }) {
  const count = useQuery({
    queryKey: queryKeys.performerProposalCount(libraryId ?? ''),
    queryFn: ({ signal }) => countPerformerProposals(libraryId ?? '', signal),
    enabled: Boolean(libraryId),
    staleTime: 60_000,
  });
  if (!count.data) return null;
  return (
    <span
      aria-label={t`${count.data} waiting`}
      className="ms-auto shrink-0 rounded-full bg-crimson-700 px-2 py-0.5 text-xs font-medium text-pearl-50"
    >
      {count.data > 999 ? '999+' : count.data}
    </span>
  );
}

// Retain drafts when switching sections without subscribing to hidden panels.
function AdminPanel({ active, children }: { active: boolean; children: React.ReactNode }) {
  const [visited, setVisited] = useState(active);
  if (active && !visited) setVisited(true);
  if (!active && !visited) return null;
  return <React.Activity mode={active ? 'visible' : 'hidden'}>{children}</React.Activity>;
}

const Admin: React.FC = () => {
  const { user, isLoading } = useSessionAuth();
  const scrollSurface = useAppScrollSurface();
  const headerRef = useRef<HTMLElement>(null);
  const contentRef = useRef<HTMLDivElement>(null);

  const navigationLinksRef = useRef(new Map<AdministrationSectionId, HTMLAnchorElement>());
  const [stickyHeaderHeight, setStickyHeaderHeight] = useState(0);
  // The router's hash names the section a link opened (/admin#client-policy, and the redirects
  // from the old Settings addresses); the window's is the fallback for a direct load.
  const routerHash = useLocation({ select: (location) => location.hash });
  const [activeSection, setActiveSection] = useState(
    () => sectionOfHash(routerHash) ?? currentAdministrationSection()
  );
  const navigate = useNavigate();
  const chooseSection = (id: AdministrationSectionId) => {
    if (window.location.hash !== '#' + id) window.history.pushState(null, '', '#' + id);
    setActiveSection(id);
  };
  const navigateSection = (
    event: React.MouseEvent<HTMLAnchorElement>,
    id: AdministrationSectionId
  ) => {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey)
      return;
    event.preventDefault();
    chooseSection(id);
  };
  const previousSection = useRef(activeSection);
  const parentSection =
    subSections.find((item) => item.id === activeSection)?.parent ?? activeSection;
  const tabs = subSections.filter((item) => item.parent === parentSection);
  const seenRouterHash = useRef(routerHash);
  const [selectedLibraryId, setSelectedLibraryId] = useState<string | null>(null);

  useLayoutEffect(() => {
    const header = headerRef.current;
    if (!header) return;

    const syncHeaderHeight = () => {
      setStickyHeaderHeight(Math.ceil(header.getBoundingClientRect().height));
    };

    syncHeaderHeight();
    if (typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', syncHeaderHeight);
      return () => window.removeEventListener('resize', syncHeaderHeight);
    }

    const observer = new ResizeObserver(syncHeaderHeight);
    observer.observe(header);
    return () => observer.disconnect();
  }, [isLoading]);

  // A link inside Admin (People Identification's "Manage plugin activation" opens Plugins)
  // navigates through the router, which fires no hashchange: follow the router's hash too.
  useEffect(() => {
    if (seenRouterHash.current === routerHash) return;
    seenRouterHash.current = routerHash;
    const section = sectionOfHash(routerHash);
    if (section) setActiveSection(section);
  }, [routerHash]);

  useEffect(() => {
    const syncSection = () => setActiveSection(currentAdministrationSection());
    window.addEventListener('hashchange', syncSection);
    window.addEventListener('popstate', syncSection);
    return () => {
      window.removeEventListener('hashchange', syncSection);
      window.removeEventListener('popstate', syncSection);
    };
  }, []);

  useEffect(() => {
    const activeLink = navigationLinksRef.current.get(parentSection);
    if (typeof activeLink?.scrollIntoView === 'function') {
      activeLink.scrollIntoView({
        block: 'nearest',
        inline: 'nearest',
        behavior: 'auto',
      });
    }
  }, [activeSection, parentSection]);

  useEffect(() => {
    if (previousSection.current === activeSection) return;
    previousSection.current = activeSection;
    contentRef.current?.focus({ preventScroll: true });
    if (scrollSurface) scrollSurface.scrollTop = 0;
  }, [activeSection, scrollSurface]);

  if (isLoading) {
    return (
      <div
        role="status"
        className="flex min-h-[70vh] items-center justify-center px-4 py-10 text-sm text-pearl-500"
      >
        {t`Loading administration…`}
      </div>
    );
  }

  if (!hasAdminAccess(user)) {
    return <HomeRedirect />;
  }

  return (
    <div className="min-h-full bg-noir-950 px-4 pb-6 sm:px-6 lg:px-8">
      <div
        className="mx-auto max-w-7xl"
        style={
          {
            '--admin-sticky-header-height': `${stickyHeaderHeight}px`,
          } as React.CSSProperties
        }
      >
        <header
          ref={headerRef}
          data-testid="administration-header"
          className="sticky top-0 z-30 border-b border-noir-700 bg-noir-950 py-4"
        >
          <div className="flex flex-col gap-4 lg:flex-row lg:items-end lg:justify-between">
            <div>
              <h1 className="text-2xl font-semibold tracking-tight text-pearl-50">
                {t`Administration`}
              </h1>
            </div>
          </div>
        </header>

        <div className="grid gap-8 py-6 lg:grid-cols-[248px_minmax(0,1fr)]">
          <nav
            aria-label={t`Administration`}
            className="sticky top-[var(--admin-sticky-header-height)] z-20 -mx-4 flex gap-1 overflow-x-auto bg-noir-950 px-4 py-2 [scrollbar-width:none] sm:-mx-6 sm:px-6 lg:top-[calc(var(--admin-sticky-header-height)+1.5rem)] lg:z-auto lg:mx-0 lg:block lg:max-h-[calc(100vh-var(--admin-sticky-header-height)-2.5rem)] lg:self-start lg:space-y-1 lg:overflow-y-auto lg:bg-transparent lg:px-0 lg:py-0"
          >
            <select
              aria-label={t`Administration`}
              value={parentSection}
              className="min-h-[44px] w-full rounded-md border border-noir-700 bg-noir-850 px-3 lg:hidden"
              onChange={(event) => {
                const section = administrationSections.find(
                  (item) => item.id === event.target.value
                );
                if (!section) return;
                if (section.id === 'possible-same-performers') {
                  void navigate({
                    to: '/admin/performers/review',
                    search: selectedLibraryId ? { library: selectedLibraryId } : {},
                  });
                } else chooseSection(section.id);
              }}
            >
              {administrationSections.map((section) => (
                <option key={section.id} value={section.id}>
                  {section.label()}
                </option>
              ))}
            </select>
            {administrationSections.map((section) => {
              const Icon = section.icon;
              const label = section.label();
              const isActive = section.id === parentSection;
              // The review queue is its own full-width page, with its waiting count.
              if (section.id === 'possible-same-performers') {
                return (
                  <Link
                    key={section.id}
                    to="/admin/performers/review"
                    search={selectedLibraryId ? { library: selectedLibraryId } : {}}
                    title={label}
                    aria-current={isActive ? 'location' : undefined}
                    className={`hidden lg:flex min-h-[44px] shrink-0 items-center gap-2 whitespace-nowrap rounded-md px-3 text-sm transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 lg:w-full lg:min-w-0 lg:gap-3 ${
                      isActive
                        ? 'bg-noir-800 font-medium text-pearl-100'
                        : 'text-pearl-400 hover:bg-noir-800 hover:text-pearl-100'
                    }`}
                  >
                    <Icon className={`h-4 w-4 shrink-0 ${isActive ? 'text-crimson-400' : ''}`} />
                    <span className="lg:min-w-0 lg:whitespace-normal lg:leading-tight">
                      {label}
                    </span>
                    <PerformerProposalBadge libraryId={selectedLibraryId} />
                  </Link>
                );
              }
              return (
                <a
                  key={section.id}
                  ref={(element) => {
                    if (element) navigationLinksRef.current.set(section.id, element);
                    else navigationLinksRef.current.delete(section.id);
                  }}
                  href={`#${section.id}`}
                  onClick={(event) => navigateSection(event, section.id)}
                  title={label}
                  aria-current={isActive ? 'location' : undefined}
                  className={`hidden lg:flex min-h-[44px] shrink-0 items-center gap-2 whitespace-nowrap rounded-md px-3 text-sm transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 lg:w-full lg:min-w-0 lg:gap-3 ${
                    isActive
                      ? 'bg-noir-800 font-medium text-pearl-100'
                      : 'text-pearl-400 hover:bg-noir-800 hover:text-pearl-100'
                  }`}
                >
                  <Icon className={`h-4 w-4 shrink-0 ${isActive ? 'text-crimson-400' : ''}`} />
                  <span className="lg:min-w-0 lg:whitespace-normal lg:leading-tight">{label}</span>
                </a>
              );
            })}
          </nav>

          {/* The app shell owns <main>; this is the section focus target named for its purpose. */}
          <div
            ref={contentRef}
            role="region"
            aria-label={t`Administration content`}
            tabIndex={-1}
            className="min-w-0 focus:outline-none"
          >
            {tabs.length > 0 && (
              <div className="mb-5 flex flex-wrap gap-x-5 border-b border-noir-700">
                {[
                  ...administrationSections.filter((item) => item.id === parentSection),
                  ...tabs,
                ].map((item) => (
                  <a
                    key={item.id}
                    href={'#' + item.id}
                    aria-current={activeSection === item.id ? 'page' : undefined}
                    onClick={(event) => navigateSection(event, item.id)}
                    className="inline-flex min-h-11 items-center border-b-2 border-transparent text-sm font-medium text-pearl-400 hover:text-pearl-100 aria-[current=page]:border-crimson-400 aria-[current=page]:text-pearl-50"
                  >
                    {item.label()}
                  </a>
                ))}
              </div>
            )}
            <div
              id="libraries"
              hidden={activeSection !== 'libraries'}
              className="admin-section-anchor space-y-6"
            >
              <AdminPanel active={activeSection === 'libraries'}>
                <AdminHeaderActions selectedLibraryId={selectedLibraryId} />
              </AdminPanel>
              <LibrarySourcesAdmin
                view="all"
                active={activeSection === 'libraries'}
                selectedLibraryId={selectedLibraryId}
                onSelectedLibraryChange={setSelectedLibraryId}
              />
            </div>
            <div
              hidden={activeSection !== 'media-processing'}
              className="[&>section]:mt-0 [&>section]:border-t-0 [&>section]:pt-0"
            >
              {activeSection === 'media-processing' && selectedLibraryId ? (
                <LibraryProcessingAdmin key={selectedLibraryId} libraryId={selectedLibraryId} />
              ) : (
                <p className="text-sm text-pearl-400">{t`Select a library in Library first.`}</p>
              )}
              {activeSection === 'media-processing' ? (
                <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
                  <MediaProcessingTools libraryId={selectedLibraryId} />
                </React.Suspense>
              ) : null}
            </div>
            <div
              hidden={activeSection !== 'metadata-providers'}
              className="[&>section]:mt-0 [&>section]:border-t-0 [&>section]:pt-0"
            >
              <AdminPanel active={activeSection === 'metadata-providers'}>
                <MetadataProvidersAdmin />
              </AdminPanel>
            </div>
            <div
              hidden={activeSection !== 'review-inbox'}
              className="[&>section]:mt-0 [&>section]:border-t-0 [&>section]:pt-0"
            >
              {activeSection === 'review-inbox' && (
                <ReviewInboxAdmin libraryId={selectedLibraryId} />
              )}
            </div>
            {/* An old #possible-same-performers link lands here: the queue has its own page. */}
            <div hidden={activeSection !== 'possible-same-performers'}>
              <section id="possible-same-performers" className="admin-section-anchor">
                <h2 className="text-lg font-semibold text-pearl-50">
                  {t`Possible same performers`}
                </h2>
                <p className="mt-1 max-w-2xl text-sm text-pearl-500">
                  {t`The review queue has its own page under Performers → Review.`}
                </p>
                <Link
                  to="/admin/performers/review"
                  search={selectedLibraryId ? { library: selectedLibraryId } : {}}
                  className="mt-4 inline-flex min-h-[44px] items-center rounded-md bg-crimson-600 px-4 text-sm font-medium text-pearl-50 hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-300"
                >
                  {t`Open the review queue`}
                </Link>
              </section>
            </div>
            <div hidden={activeSection !== 'featured-categories'}>
              {selectedLibraryId && activeSection === 'featured-categories' ? (
                <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
                  <FeaturedCategoriesAdmin key={selectedLibraryId} libraryId={selectedLibraryId} />
                </React.Suspense>
              ) : (
                <p className="text-sm text-pearl-400">{t`Select a library in Library first.`}</p>
              )}
            </div>
            <div
              hidden={activeSection !== 'catalog-transfer'}
              className="[&>section]:mt-0 [&>section]:border-t-0 [&>section]:pt-0"
            >
              <AdminPanel active={activeSection === 'catalog-transfer'}>
                <CatalogTransferAdmin />
              </AdminPanel>
            </div>
            <div
              hidden={activeSection !== 'operational-jobs'}
              className="[&>section]:mt-0 [&>section]:border-t-0 [&>section]:pt-0"
            >
              {activeSection === 'operational-jobs' && <JobOperationsAdmin />}
              {activeSection === 'operational-jobs' ? <GpuQuarantineAdmin /> : null}
            </div>
            <div
              hidden={activeSection !== 'performance'}
              className="[&>section]:mt-0 [&>section]:border-t-0 [&>section]:pt-0"
            >
              {activeSection === 'performance' && (
                <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
                  <PerformanceAdmin />
                </React.Suspense>
              )}
            </div>
            <div
              hidden={activeSection !== 'problem-reports'}
              className="[&>section]:mt-0 [&>section]:border-t-0 [&>section]:pt-0"
            >
              {activeSection === 'problem-reports' ? (
                <React.Suspense fallback={<p role="status">{t`Loading problem reports…`}</p>}>
                  <ProblemReportsAdmin />
                </React.Suspense>
              ) : null}
            </div>
            <div
              hidden={activeSection !== 'plugins'}
              className="[&>section]:mt-0 [&>section]:border-t-0 [&>section]:pt-0"
            >
              <AdminPanel active={activeSection === 'plugins'}>
                <React.Suspense fallback={<p role="status">{t`Loading plugins…`}</p>}>
                  <PluginsAdmin />
                </React.Suspense>
              </AdminPanel>
            </div>
            <div hidden={activeSection !== 'client-policy'}>
              {activeSection === 'client-policy' ? (
                <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
                  <ClientPolicyAdmin />
                </React.Suspense>
              ) : null}
            </div>
            <div hidden={activeSection !== 'media-players'}>
              {activeSection === 'media-players' ? (
                <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
                  <MediaPlayersAdmin />
                </React.Suspense>
              ) : null}
            </div>
            <div hidden={activeSection !== 'people-identification'}>
              {activeSection === 'people-identification' ? (
                <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
                  <PeopleIdentificationAdmin />
                </React.Suspense>
              ) : null}
            </div>
            <div hidden={activeSection !== 'server'}>
              {activeSection === 'server' ? (
                <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
                  <ServerIdentityAdmin />
                  <a
                    className="inline-flex min-h-11 items-center px-3 text-sm text-crimson-300 hover:underline"
                    href="/licenses.txt"
                    target="_blank"
                    rel="noopener noreferrer"
                  >{t`Open-source credits`}</a>
                </React.Suspense>
              ) : null}
            </div>
            <div hidden={activeSection !== 'duplicate-review'}>
              <AdminPanel active={activeSection === 'duplicate-review'}>
                <DedupeReviewAdmin />
              </AdminPanel>
            </div>
            <div hidden={activeSection !== 'assisted-curation'}>
              <AdminPanel active={activeSection === 'assisted-curation'}>
                <AssistedCurationAdmin />
              </AdminPanel>
            </div>
          </div>
        </div>
      </div>
    </div>
  );
};

export default Admin;
