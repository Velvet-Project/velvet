import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';
import userEvent from '@testing-library/user-event';

import SceneEditDialog from '../SceneEditDialog';
import * as catalogApi from '../../platform/admin/catalogEntitiesApi';

afterEach(() => vi.restoreAllMocks());

it('opens the generation panel from its tab and disables that tab while saving', async () => {
  const user = userEvent.setup();
  const save = vi.fn();
  const close = vi.fn();
  const props = {
    isOpen: true,
    presentation: 'page' as const,
    sceneTitle: 'Scene',
    libraryId: 'main',
    relationships: { performer: [], studio: [], tag: [], group: [] },
    visibleKinds: [],
    unavailableKinds: [],
    onClose: close,
    onSave: save,
    maintenance: <p>Provider matches</p>,
    artwork: <p>Choose poster</p>,
    generation: <p>Thumbnail and scrubber controls</p>,
  };
  const client = new QueryClient();
  const editor = (saving: boolean) => (
    <QueryClientProvider client={client}>
      <SceneEditDialog {...props} isSaving={saving} />
    </QueryClientProvider>
  );
  const { rerender } = render(editor(false));
  await user.click(screen.getByRole('tab', { name: 'Metadata' }));
  expect(screen.getByRole('button', { name: 'Done' })).toBeVisible();
  expect(screen.queryByRole('button', { name: 'Save changes' })).not.toBeInTheDocument();
  await user.click(screen.getByRole('button', { name: 'Done' }));
  expect(close).toHaveBeenCalledTimes(1);
  expect(save).not.toHaveBeenCalled();
  await user.click(screen.getByRole('tab', { name: 'Details' }));
  await user.type(screen.getByLabelText('Title'), ' draft');
  expect(screen.queryByRole('button', { name: 'Generate…' })).not.toBeInTheDocument();
  await user.click(screen.getByRole('tab', { name: 'Generate' }));
  expect(screen.getByRole('tab', { name: 'Generate' })).toHaveFocus();
  expect(screen.getByText('Thumbnail and scrubber controls')).toBeVisible();
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeVisible();
  expect(save).not.toHaveBeenCalled();
  await user.click(screen.getByRole('tab', { name: 'Details' }));
  expect(screen.getByLabelText('Title')).toHaveValue('Scene draft');
  rerender(editor(true));
  expect(screen.getByRole('tab', { name: 'Generate' })).toBeDisabled();
});

it('keeps selected chips inside searchable fields and replaces the single studio without losing tags', async () => {
  const user = userEvent.setup();
  const entity = (
    id: string,
    name: string,
    kind: catalogApi.CatalogEntityKind
  ): catalogApi.CatalogEntity => ({
    id,
    name,
    kind,
    libraryId: 'main',
    description: '',
    parentId: null,
    sceneCount: 0,
    artworkState: 'missing',
    artworkUrl: '',
    createdAt: '',
    updatedAt: '',
  });
  const oldStudio = entity('old', 'Original studio', 'studio');
  const newStudio = entity('new', 'New studio', 'studio');
  const originalTag = entity('tag-1', 'Original tag', 'tag');
  const addedTag = entity('tag-2', 'Added tag', 'tag');
  // Every kind is searched on the server: studios as directory summary rows, tags
  // through the entity list.
  const directory = vi
    .spyOn(catalogApi, 'listCatalogEntityDirectorySummary')
    .mockImplementation(async (_, kind) => ({
      items:
        kind === 'studio'
          ? [{ id: newStudio.id, name: newStudio.name, sceneCount: 0, artworkUrl: '' }]
          : [],
      total: kind === 'studio' ? 1 : 0,
    }));
  const list = vi
    .spyOn(catalogApi, 'listCatalogEntities')
    .mockImplementation(async (_, _kind, _cursor, _signal, _limit, search) => ({
      items: search === 'absent' ? [] : [addedTag],
      total: 1,
      nextCursor: null,
    }));
  const save = vi.fn();
  const close = vi.fn();
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <SceneEditDialog
        isOpen
        sceneTitle="Scene"
        libraryId="main"
        relationships={{ performer: [], studio: [oldStudio], tag: [originalTag], group: [] }}
        visibleKinds={['studio', 'tag']}
        unavailableKinds={[]}
        isSaving={false}
        onClose={close}
        onSave={save}
      />
    </QueryClientProvider>
  );
  expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
  expect(screen.queryByRole('listbox')).not.toBeInTheDocument();
  const studio = screen.getByRole('combobox', { name: 'Search Studio' });
  await user.click(studio);
  await user.click(await screen.findByRole('option', { name: 'New studio' }));
  // Headless UI refocuses the input on the next animation frame after a choice. Let that frame
  // run before using the next field; otherwise it pulls focus back from the field just opened.
  await act(() => new Promise<void>((resolve) => requestAnimationFrame(() => resolve())));
  expect(screen.queryByRole('button', { name: 'Remove Original studio' })).not.toBeInTheDocument();
  expect(screen.getByRole('button', { name: 'Remove New studio' })).toBeVisible();
  const tags = screen.getByRole('combobox', { name: 'Search Tags' });
  await user.click(tags);
  await user.click(await screen.findByRole('option', { name: 'Added tag' }));
  await user.type(tags, 'absent');
  expect(await screen.findByText('No matches found.')).toBeVisible();
  expect(screen.getByRole('button', { name: 'Remove Added tag' })).toBeVisible();
  await user.keyboard('{Escape}');
  expect(close).not.toHaveBeenCalled();
  expect(screen.queryByRole('listbox')).not.toBeInTheDocument();
  expect(tags).toHaveValue('absent');
  await user.click(screen.getByRole('button', { name: 'Remove Original tag' }));
  await user.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(save).toHaveBeenCalledWith({
    title: 'Scene',
    relationshipIds: {
      performer: [],
      studio: ['new'],
      tag: ['tag-2'],
      group: [],
    },
  });
  list.mockRestore();
  directory.mockRestore();
});

it('edits only dirty metadata, preserves blank overrides and makes reset an explicit save operation', () => {
  const save = vi.fn();
  const client = new QueryClient();
  const props = {
    isOpen: true,
    sceneTitle: 'Title',
    libraryId: 'main',
    relationships: { performer: [], studio: [], tag: [], group: [] },
    visibleKinds: [],
    unavailableKinds: [],
    isSaving: false,
    onClose: vi.fn(),
    onSave: save,
  };
  const editor = (description: string) => (
    <QueryClientProvider client={client}>
      <SceneEditDialog
        {...props}
        sceneMetadata={{
          description,
          releaseDate: '2022-09-05',
          studioCode: '153544',
          director: 'Director',
          urls: ['https://studio.example/scene'],
          customFields: { note: 'Old note' },
          metadataOverrides: ['studioCode'],
        }}
        maintenance={<button type="button">Refresh metadata</button>}
      />
    </QueryClientProvider>
  );
  const { rerender } = render(editor('Original'));
  fireEvent.change(screen.getByLabelText('Description'), { target: { value: '' } });
  fireEvent.change(screen.getByLabelText('Release date'), { target: { value: '2020-01-02' } });
  fireEvent.click(screen.getByRole('tab', { name: 'Metadata' }));
  rerender(editor('Refreshed'));
  fireEvent.click(screen.getByRole('tab', { name: 'Details' }));
  expect(screen.getByLabelText('Description')).toHaveValue('');
  expect(screen.getByLabelText('Release date')).toHaveValue('2020-01-02');
  fireEvent.click(screen.getByRole('button', { name: 'Reset Studio code to provider metadata' }));
  expect(save).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(save).toHaveBeenCalledWith({
    title: 'Title',
    description: '',
    releaseDate: '2020-01-02',
    resetFields: ['studioCode'],
    relationshipIds: { performer: [], studio: [], tag: [], group: [] },
  });
});

it('edits external IDs and group membership with the scene details', async () => {
  const fetchSpy = vi.spyOn(globalThis, 'fetch').mockResolvedValue(
    Response.json({
      items: [
        {
          id: 'group-1',
          libraryId: 'main',
          kind: 'group',
          name: 'Feature collection',
          description: '',
          parentId: null,
          createdAt: '2026-09-19T00:00:00Z',
          updatedAt: '2026-09-19T00:00:00Z',
        },
      ],
      total: 1,
      nextCursor: null,
    })
  );
  const save = vi.fn();
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <SceneEditDialog
        isOpen
        sceneTitle="Tackle My Kite"
        sceneMetadata={{ metadataOverrides: [] }}
        externalAliases={[{ namespace: 'stash', externalId: '285349' }]}
        libraryId="main"
        relationships={{ performer: [], studio: [], tag: [], group: [] }}
        visibleKinds={['group']}
        unavailableKinds={[]}
        isSaving={false}
        onClose={vi.fn()}
        onSave={save}
      />
    </QueryClientProvider>
  );
  fireEvent.click(screen.getByText('More details'));
  fireEvent.change(screen.getByLabelText('External ID value 1'), {
    target: { value: '285350' },
  });
  fireEvent.focus(screen.getByRole('combobox', { name: 'Search Groups' }));
  await userEvent.click(await screen.findByRole('option', { name: 'Feature collection' }));
  fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith({
      title: 'Tackle My Kite',
      externalAliases: [{ namespace: 'stash', externalId: '285350' }],
      relationshipIds: { performer: [], studio: [], tag: [], group: ['group-1'] },
    })
  );
  fetchSpy.mockRestore();
});

it('opens manual details first and exposes Generate before the sections without losing the draft', () => {
  const save = vi.fn();
  const generate = vi.fn();
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <SceneEditDialog
        isOpen
        sceneTitle="Original title"
        libraryId="main"
        relationships={{ performer: [], studio: [], tag: [], group: [] }}
        visibleKinds={[]}
        unavailableKinds={[]}
        isSaving={false}
        onClose={vi.fn()}
        onSave={save}
        maintenance={<button type="button">Refresh metadata</button>}
        generation={
          <button type="button" onClick={generate}>
            Regenerate thumbnail
          </button>
        }
      />
    </QueryClientProvider>
  );
  const details = screen.getByRole('tab', { name: 'Details' });
  expect(details).toHaveAttribute('aria-selected', 'true');
  expect(screen.queryByText('Connections')).not.toBeInTheDocument();
  expect(
    screen.queryByText('Choose the people, studio, and tags shown with this scene.')
  ).not.toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Generate…' })).not.toBeInTheDocument();
  const close = screen.getByRole('button', { name: 'Close scene editor' });
  const doneButton = screen.getByRole('button', { name: 'Done' });
  expect(screen.queryByRole('button', { name: 'Save changes' })).not.toBeInTheDocument();
  close.focus();
  fireEvent.keyDown(close, { key: 'Tab', shiftKey: true });
  expect(doneButton).toHaveFocus();
  fireEvent.keyDown(doneButton, { key: 'Tab' });
  expect(close).toHaveFocus();
  expect(screen.queryByRole('button', { name: 'Refresh metadata' })).not.toBeInTheDocument();
  fireEvent.change(screen.getByLabelText('Title'), { target: { value: 'My title' } });
  fireEvent.click(screen.getByRole('tab', { name: 'Generate' }));
  expect(screen.getByRole('tab', { name: 'Generate' })).toHaveAttribute('aria-selected', 'true');
  expect(generate).not.toHaveBeenCalled();
  expect(save).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole('button', { name: 'Regenerate thumbnail' }));
  expect(generate).toHaveBeenCalledTimes(1);
  expect(save).not.toHaveBeenCalled();
  expect(screen.queryByRole('button', { name: 'Save changes' })).not.toBeInTheDocument();
  fireEvent.click(screen.getByRole('tab', { name: 'Metadata' }));
  expect(screen.getByRole('button', { name: 'Refresh metadata' })).toBeVisible();
  close.focus();
  fireEvent.keyDown(close, { key: 'Tab', shiftKey: true });
  expect(screen.getByRole('button', { name: 'Refresh metadata' })).toHaveFocus();
  fireEvent.click(details);
  expect(screen.getByLabelText('Title')).toHaveValue('My title');
  fireEvent.click(
    within(screen.getByRole('tabpanel')).getByRole('button', { name: 'Save changes' })
  );
  expect(save).toHaveBeenCalledWith({
    title: 'My title',
    relationshipIds: { performer: [], studio: [], tag: [], group: [] },
  });
});

it('keeps a dirty title when metadata refresh returns a new scene while hydrating untouched fields', () => {
  const client = new QueryClient();
  const save = vi.fn();
  const props = {
    isOpen: true,
    libraryId: 'main',
    visibleKinds: [],
    unavailableKinds: [],
    isSaving: false,
    onClose: vi.fn(),
    onSave: save,
  };
  const editor = (
    sceneTitle: string,
    relationships: React.ComponentProps<typeof SceneEditDialog>['relationships']
  ) => (
    <QueryClientProvider client={client}>
      <SceneEditDialog {...props} sceneTitle={sceneTitle} relationships={relationships} />
    </QueryClientProvider>
  );
  const { rerender } = render(
    editor('Original', { performer: [], studio: [], tag: [], group: [] })
  );
  fireEvent.change(screen.getByLabelText('Title'), { target: { value: 'My draft' } });
  rerender(
    editor('Refreshed provider title', {
      performer: [],
      studio: [],
      tag: [{ id: 'new-tag', name: 'New tag' } as never],
      group: [],
    })
  );
  expect(screen.getByLabelText('Title')).toHaveValue('My draft');
  fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(save).toHaveBeenCalledWith({
    title: 'My draft',
    relationshipIds: { performer: [], studio: [], tag: ['new-tag'], group: [] },
  });
});

it('searches studios on the server as summary rows and never reads the whole directory', async () => {
  const user = userEvent.setup();
  const summary = vi
    .spyOn(catalogApi, 'listCatalogEntityDirectorySummary')
    .mockImplementation(async (_library, _kind, _signal, query) => ({
      items: (query.q ?? '').toLowerCase().startsWith('dir')
        ? [{ id: 'studio-1', name: 'Directory studio', sceneCount: 3, artworkUrl: '' }]
        : [],
      total: 1,
    }));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <SceneEditDialog
        isOpen
        sceneTitle="Scene"
        libraryId="main"
        relationships={{ performer: [], studio: [], tag: [], group: [] }}
        visibleKinds={['studio']}
        unavailableKinds={[]}
        isSaving={false}
        onClose={vi.fn()}
        onSave={vi.fn()}
      />
    </QueryClientProvider>
  );
  await user.type(screen.getByRole('combobox', { name: 'Search Studio' }), 'Dir');
  expect(await screen.findByRole('option', { name: 'Directory studio' })).toBeVisible();
  expect(summary).toHaveBeenLastCalledWith('main', 'studio', expect.anything(), {
    limit: 50,
    q: 'Dir',
  });
});

it('uses film labels throughout the film editor page', () => {
  const close = vi.fn();
  render(
    <QueryClientProvider client={new QueryClient()}>
      <SceneEditDialog
        isOpen
        sceneTitle="Archive"
        poster="/poster.jpg"
        libraryId="main"
        isSaving={false}
        relationships={{ performer: [], studio: [], tag: [], group: [] }}
        visibleKinds={[]}
        unavailableKinds={[]}
        onClose={close}
        onSave={vi.fn()}
        presentation="page"
        sceneMetadata={{
          contentType: 'film',
          contentTypeOverride: 'film',
          metadataOverrides: [],
          description: '',
          releaseDate: '',
          studioCode: '',
          director: '',
          urls: [],
          customFields: {},
        }}
      />
    </QueryClientProvider>
  );
  expect(screen.getByRole('heading', { name: 'Edit film' })).toBeVisible();
  expect(document.querySelector('header img[src="/poster.jpg"]')).toHaveClass(
    'object-contain',
    'w-auto'
  );
  expect(screen.getByRole('tablist', { name: 'Film editor sections' })).toBeVisible();
  expect(screen.queryByText('Back to scene')).toBeNull();
  fireEvent.click(screen.getByRole('button', { name: 'Back to film' }));
  expect(close).toHaveBeenCalledTimes(1);
});

it('clears a manual film override by switching back to the location defaults', () => {
  const save = vi.fn();
  render(
    <QueryClientProvider client={new QueryClient()}>
      <SceneEditDialog
        isOpen
        sceneTitle="Archive"
        libraryId="main"
        isSaving={false}
        relationships={{ performer: [], studio: [], tag: [], group: [] }}
        visibleKinds={[]}
        unavailableKinds={[]}
        onClose={vi.fn()}
        onSave={save}
        sceneMetadata={{
          contentType: 'film',
          contentTypeOverride: 'film',
          metadataOverrides: [],
          description: '',
          releaseDate: '',
          studioCode: '',
          director: '',
          urls: [],
          customFields: {},
        }}
      />
    </QueryClientProvider>
  );
  const type = screen.getByRole('combobox', { name: 'Content type' });
  expect(type).toHaveValue('film');
  fireEvent.change(type, { target: { value: 'inherit' } });
  fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(save).toHaveBeenCalledWith(
    expect.objectContaining({ title: 'Archive', contentTypeOverride: 'inherit' })
  );
});

it.each([
  ['artwork', 'Artwork'],
  ['metadata', 'Metadata'],
  ['info', 'Info'],
  ['unknown', 'Details'],
])('opens the %s editor shortcut with optional tabs omitted', (initialSection, name) => {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <SceneEditDialog
        isOpen
        presentation="page"
        isSaving={false}
        sceneTitle="Title"
        libraryId="main"
        initialSection={initialSection}
        relationships={{ performer: [], studio: [], tag: [], group: [] }}
        visibleKinds={[]}
        unavailableKinds={[]}
        onClose={vi.fn()}
        onSave={vi.fn()}
        maintenance={<p>Provider matches</p>}
        artwork={<p>Choose poster</p>}
        mediaDetails={<p>Media details</p>}
      />
    </QueryClientProvider>
  );
  expect(screen.getByRole('tab', { name })).toHaveAttribute('aria-selected', 'true');
  if (name !== 'Details') expect(screen.getByLabelText('Title')).not.toHaveFocus();
});
