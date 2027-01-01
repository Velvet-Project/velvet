import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import PerformerReviewQueue from '../PerformerReviewQueue';
import {
  decidePerformerProposal,
  listPerformerProposals,
  markPerformerProposalSeen,
  type PerformerProposal,
  type PerformerProposalPage,
} from '../../../../platform/admin/performerProposalsApi';
import { VelvetSdkError } from '../../../../platform/velvet/velvetSdkError';

const summaries = vi.hoisted(() => vi.fn());
vi.mock('../../../../platform/velvet/canonicalScenesSdk', () => ({
  listSceneSummaries: summaries,
}));

type Performer = PerformerProposal['performers'][number];

const performer = (id: string, name: string, stashdb: string, extra: Partial<Performer> = {}) =>
  ({
    id,
    name,
    missing: false,
    aliases: [],
    sceneCount: 3,
    country: 'CZ',
    providerIds: [
      {
        namespace: 'stashdb',
        externalId: stashdb,
        url: `https://stashdb.org/performers/${stashdb}`,
      },
    ],
    ...extra,
  }) as Performer;

const proposal = (extra: Partial<PerformerProposal>): PerformerProposal =>
  ({
    id: 'item',
    kind: 'pair',
    reason: 'contradicted',
    status: 'pending',
    nameKeys: [],
    corroborations: [],
    contradictions: [],
    stashdbPeople: [],
    mergeable: true,
    observedAt: '2026-11-19T00:00:00Z',
    performers: [],
    ...extra,
  }) as PerformerProposal;

const twoPairs = (): PerformerProposalPage => ({
  total: 2,
  items: [
    proposal({
      id: 'twins',
      reason: 'stashdb_people_differ',
      nameKeys: ['bea example'],
      corroborations: ['shared_scene'],
      contradictions: ['stashdb_people_differ'],
      stashdbPeople: [
        { externalId: 's-1', url: 'https://stashdb.org/performers/s-1' },
        { externalId: 's-2', url: 'https://stashdb.org/performers/s-2' },
      ],
      mergeable: false,
      performers: [performer('a', 'Bea Example', 's-1'), performer('b', 'Bea Example', 's-2')],
    }),
    proposal({
      id: 'names',
      nameKeys: ['dee example'],
      corroborations: ['shared_scene'],
      contradictions: ['country_differs'],
      performers: [
        performer('c', 'Dee Example', 's-3', {
          providerIds: [
            { namespace: 'stashdb', externalId: 's-3' },
            { namespace: 'stashdb', externalId: 's-old', retiredInto: 's-3' },
          ],
        }),
        performer('d', 'Dee Example', 't-1', {
          country: 'DE',
          providerIds: [{ namespace: 'theporndb', externalId: 't-1' }],
        }),
      ],
    }),
  ],
});

vi.mock('../../../../platform/admin/performerProposalsApi', () => ({
  listPerformerProposals: vi.fn(),
  decidePerformerProposal: vi.fn(async () => undefined),
  markPerformerProposalSeen: vi.fn(async () => undefined),
}));

const renderQueue = () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <PerformerReviewQueue libraryId="library-1" />
    </QueryClientProvider>
  );
};

const heading = () => screen.getByRole('heading', { level: 2 });

type ProviderIdMove = NonNullable<PerformerProposal['providerIdMoves']>[number];

function renderPendingProviderMove(
  previouslyUndone?: boolean,
  extra: Partial<ProviderIdMove> = {}
) {
  vi.mocked(listPerformerProposals).mockResolvedValue({
    total: 1,
    items: [
      proposal({
        id: 'rehome',
        reason: 'provider_id_rehome',
        mergeable: false,
        performers: [
          performer('source', 'Corinne One', 's-1'),
          performer('right', 'Corinne Two', 'right-id'),
        ],
        providerIdMoves: [
          {
            namespace: 'theporndb',
            externalId: 'moving',
            sourceId: 'source',
            destinationId: 'right',
            agreeingScenes: 10,
            disagreeingScenes: 2,
            contradictingScenes: 2,
            unconfirmedScenes: 20,
            ...(previouslyUndone === undefined ? {} : { previouslyUndone }),
            ...extra,
          },
        ],
      }),
    ],
  });
  renderQueue();
}

// The owner's case: two records named Aida. StashDB a02ac289 has the full profile;
// 4b698998 is a stub. ThePornDB's 80abd86c, with the same profile as a02ac289, was proposed to move
// to the stub because of one shared scene.
const aida = (): PerformerProposalPage => ({
  total: 1,
  items: [
    proposal({
      id: 'aida',
      reason: 'provider_id_rehome',
      mergeable: false,
      performers: [
        performer('aida-ru', 'Aida', 'a02ac289-0000-4000-8000-000000000000', {
          country: 'RU',
          birthDate: '1988-04-01',
          disambiguation: 'RU',
          aliases: Array.from({ length: 14 }, (_, index) => `AKA ${index}`),
          providerIds: [
            {
              namespace: 'stashdb',
              externalId: 'a02ac289-0000-4000-8000-000000000000',
              url: 'https://stashdb.org/performers/a02ac289-0000-4000-8000-000000000000',
            },
            { namespace: 'theporndb', externalId: '80abd86c-0000-4000-8000-000000000000' },
          ],
          profile: {
            country: 'RU',
            birthDate: '1988-04-01',
            disambiguation: 'RU',
            heightCm: 166,
            hairColor: 'BRUNETTE',
            eyeColor: 'BROWN',
            careerStartYear: 2008,
            careerEndYear: 2014,
            akaCount: 14,
            links: ['https://www.iafd.com/person.rme/id=aida'],
            studios: ['Studio A'],
          },
          providerProfiles: [
            {
              namespace: 'theporndb',
              externalId: '80abd86c-0000-4000-8000-000000000000',
              url: 'https://theporndb.example/performers/80abd86c-0000-4000-8000-000000000000',
              profile: {
                name: 'Aida',
                country: 'RU',
                birthDate: '1988-04-01',
                heightCm: 166,
                hairColor: 'BRUNETTE',
                eyeColor: 'BROWN',
                akaCount: 9,
                links: ['https://www.iafd.com/person.rme/id=aida/'],
                studios: [],
              },
            },
          ],
        }),
        performer('aida-stub', 'Aida', '4b698998-0000-4000-8000-000000000000', {
          country: undefined,
          disambiguation: '2014, 18videoz',
          sceneCount: 1,
          profile: {
            disambiguation: '2014, 18videoz',
            hairColor: 'BLACK',
            akaCount: 0,
            links: [],
            studios: [],
          },
        }),
      ],
      providerIdMoves: [
        {
          namespace: 'theporndb',
          externalId: '80abd86c-0000-4000-8000-000000000000',
          sourceId: 'aida-ru',
          destinationId: 'aida-stub',
          agreeingScenes: 1,
          disagreeingScenes: 0,
          contradictingScenes: 0,
          unconfirmedScenes: 0,
        },
      ],
      scenes: [
        {
          id: 'scene-shared',
          title: 'Shared Scene',
          studio: '18videoz',
          credits: [
            {
              provider: 'stashdb',
              namespace: 'stashdb',
              externalId: '4b698998-0000-4000-8000-000000000000',
              name: 'Aida',
              performerId: 'aida-stub',
            },
            {
              provider: 'theporndb',
              namespace: 'theporndb',
              externalId: '80abd86c-0000-4000-8000-000000000000',
              name: 'Aida',
              performerId: 'aida-ru',
            },
          ],
        },
      ],
    }),
  ],
});

describe('PerformerReviewQueue', () => {
  beforeEach(() => {
    summaries.mockReset().mockResolvedValue({ items: [] });
    vi.mocked(listPerformerProposals).mockReset();
    vi.mocked(listPerformerProposals).mockImplementation(async () => twoPairs());
    vi.mocked(decidePerformerProposal).mockReset();
    vi.mocked(decidePerformerProposal).mockResolvedValue(undefined);
    vi.mocked(markPerformerProposalSeen).mockReset();
    vi.mocked(markPerformerProposalSeen).mockResolvedValue(undefined);
    try {
      window.localStorage.removeItem('velvet.possibleSamePerformers.reasons');
      window.localStorage.removeItem('velvet.possibleSamePerformers.reasons.v2');
    } catch {
      // No storage in this environment.
    }
  });

  it('aborts an unanswered list request at 20 seconds and loads on retry', async () => {
    const api = await vi.importActual<
      typeof import('../../../../platform/admin/performerProposalsApi')
    >('../../../../platform/admin/performerProposalsApi');
    vi.mocked(listPerformerProposals)
      .mockImplementationOnce(api.listPerformerProposals)
      .mockImplementationOnce(api.listPerformerProposals);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    vi.useFakeTimers();
    const timeout = vi.spyOn(AbortSignal, 'timeout').mockImplementation((ms) => {
      const controller = new AbortController();
      setTimeout(() => controller.abort(new DOMException('Timed out', 'TimeoutError')), ms);
      return controller.signal;
    });
    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockImplementationOnce(async (input) => {
        if (!(input instanceof Request)) throw new Error('Expected a request');
        return new Promise<Response>((_, reject) => {
          input.signal.addEventListener('abort', () => reject(input.signal.reason), { once: true });
        });
      })
      .mockResolvedValueOnce(Response.json({ total: 0, items: [] }));
    try {
      render(
        <QueryClientProvider client={client}>
          <PerformerReviewQueue libraryId="library-1" />
        </QueryClientProvider>
      );
      await act(() => vi.advanceTimersByTimeAsync(19_999));
      expect(fetchMock).toHaveBeenCalledTimes(1);
      expect(screen.getByRole('status')).toHaveTextContent('Loading possible same performers…');
      await act(() => vi.advanceTimersByTimeAsync(2));
      expect(screen.getByRole('alert')).toHaveTextContent('The list could not be loaded.');
      expect(screen.queryByRole('status')).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
      await act(() => vi.advanceTimersByTimeAsync(5));
      expect(screen.getByText('Nothing to review.')).toBeInTheDocument();
    } finally {
      client.clear();
      fetchMock.mockRestore();
      timeout.mockRestore();
      vi.useRealTimers();
    }
  });

  it('explains a TMDB conflict without suggesting a StashDB merge', async () => {
    const pair = twoPairs().items[1]!;
    vi.mocked(listPerformerProposals).mockResolvedValue({
      total: 1,
      items: [{ ...pair, mergeable: false, contradictions: ['tmdb_people_differ'] }],
    });
    renderQueue();
    expect(await screen.findByText(/Remove the incorrect link before merging/)).toBeVisible();
    expect(screen.getByText(/Different TMDB person IDs/)).toBeVisible();
    expect(screen.getByRole('button', { name: 'Merge' })).toBeDisabled();
    expect(screen.queryByText(/merge them on StashDB/)).toBeNull();
  });

  it('shows one item at a time, keeps StashDB’s two performers from merging, decides and moves on', async () => {
    renderQueue();
    expect(await screen.findByText('1 of 2')).toBeVisible();
    expect(heading()).toHaveTextContent('Bea Example');
    const queue = screen.getByRole('navigation', { name: 'Review queue' });
    expect(within(queue).getAllByRole('button')).toHaveLength(2);
    expect(within(queue).getAllByRole('button')[0]).toHaveAttribute('aria-current', 'true');
    expect(screen.getByRole('button', { name: 'Merge' })).toBeDisabled();
    expect(screen.getByText(/merge them on StashDB/)).toBeVisible();
    expect(screen.getByText('Open both on StashDB:')).toBeTruthy();
    for (const id of ['s-1', 's-2']) {
      const link = screen.getByRole('link', { name: `Open Bea Example (${id}) on StashDB` });
      expect(link).toHaveAttribute('href', `https://stashdb.org/performers/${id}`);
      expect(link).toHaveAttribute('target', '_blank');
      expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    }
    // The reason is said once: its evidence chip would only repeat it.
    expect(screen.queryByText('StashDB lists different performers')).toBeNull();
    expect(
      within(screen.getByRole('article')).getByText('StashDB lists two performers')
    ).toBeVisible();

    fireEvent.click(screen.getByRole('button', { name: 'Not the same person' }));
    await waitFor(() =>
      expect(vi.mocked(decidePerformerProposal)).toHaveBeenCalledWith(
        'library-1',
        'twins',
        'not_same'
      )
    );
    // Auto-advance, announced politely, with focus on the new item.
    await waitFor(() => expect(heading()).toHaveTextContent('Dee Example'));
    expect(screen.getByText('2 of 2')).toBeVisible();
    expect(heading()).toHaveFocus();
    const live = document.querySelector('[aria-live="polite"]');
    expect(live).toHaveTextContent('Decision saved. 2 of 2: Dee Example');
    expect(screen.getByText('Also: 1 retired ID, merged upstream')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Merge' }));
    await waitFor(() =>
      expect(vi.mocked(decidePerformerProposal)).toHaveBeenCalledWith('library-1', 'names', 'merge')
    );
  });

  it('marks the fields that differ in text and color, and only those', async () => {
    renderQueue();
    await screen.findByText('1 of 2');
    // Both Bea records are from CZ: nothing differs.
    expect(document.querySelectorAll('mark')).toHaveLength(0);
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));
    await waitFor(() => expect(heading()).toHaveTextContent('Dee Example'));
    const highlighted = Array.from(document.querySelectorAll('mark')).map(
      (mark) => mark.textContent
    );
    expect(highlighted).toEqual(['CZ', 'DE']);
    for (const mark of document.querySelectorAll('mark')) {
      const row = mark.closest('[data-field]');
      expect(row).toHaveAttribute('data-field', 'country');
      expect(within(row as HTMLElement).getByText('differs')).toBeVisible();
    }
  });

  it('moves between items with the arrow keys, and leaves one for later', async () => {
    renderQueue();
    await screen.findByText('1 of 2');
    fireEvent.keyDown(document.body, { key: 'ArrowRight' });
    await waitFor(() => expect(heading()).toHaveTextContent('Dee Example'));
    fireEvent.keyDown(document.body, { key: 'ArrowLeft' });
    await waitFor(() => expect(heading()).toHaveTextContent('Bea Example'));
    fireEvent.keyDown(document.body, { key: 'l' });
    await waitFor(() => expect(heading()).toHaveTextContent('Dee Example'));
    expect(screen.getByText('1 of 2')).toBeVisible();
    const queue = screen.getByRole('navigation', { name: 'Review queue' });
    expect(within(queue).getAllByRole('button')[1]).toHaveTextContent('Later');
    expect(document.querySelector('[aria-live="polite"]')).toHaveTextContent(
      'Left for later. 1 of 2: Dee Example'
    );
    expect(vi.mocked(decidePerformerProposal)).not.toHaveBeenCalled();
  });

  // Moving on while a decision was saved left the next shortcut
  // deciding an item other than the one on screen.
  const threePairs = (): PerformerProposalPage => ({
    total: 3,
    items: [
      proposal({
        id: 'a',
        performers: [performer('a1', 'Ann One', 's-a1'), performer('a2', 'Ann One', 't-a2')],
      }),
      proposal({
        id: 'b',
        performers: [performer('b1', 'Bo Two', 's-b1'), performer('b2', 'Bo Two', 't-b2')],
      }),
      proposal({
        id: 'c',
        performers: [performer('c1', 'Cy Three', 's-c1'), performer('c2', 'Cy Three', 't-c2')],
      }),
    ],
  });
  const heldDecision = () => {
    let resolve: () => void = () => undefined;
    vi.mocked(decidePerformerProposal).mockImplementationOnce(
      () => new Promise<undefined>((done) => (resolve = () => done(undefined)))
    );
    return () => resolve();
  };

  it('holds the queue still while a decision is saved, then moves on from the decided item', async () => {
    vi.mocked(listPerformerProposals).mockImplementation(async () => threePairs());
    const release = heldDecision();
    renderQueue();
    await screen.findByText('1 of 3');
    fireEvent.keyDown(document.body, { key: 'r' });
    await waitFor(() =>
      expect(vi.mocked(decidePerformerProposal)).toHaveBeenCalledWith('library-1', 'a', 'not_same')
    );
    // Arrows, the queue list, Next and the decision keys do nothing until the decision settles.
    fireEvent.keyDown(document.body, { key: 'ArrowRight' });
    fireEvent.keyDown(document.body, { key: 'ArrowRight' });
    expect(heading()).toHaveTextContent('Ann One');
    const queue = screen.getByRole('navigation', { name: 'Review queue' });
    const third = within(queue).getAllByRole('button')[2];
    expect(third).toBeDisabled();
    fireEvent.click(third);
    expect(screen.getByRole('button', { name: /Next/ })).toBeDisabled();
    fireEvent.keyDown(document.body, { key: 'j' });
    expect(heading()).toHaveTextContent('Ann One');
    expect(vi.mocked(decidePerformerProposal)).toHaveBeenCalledTimes(1);

    await act(async () => release());
    await waitFor(() => expect(heading()).toHaveTextContent('Bo Two'));
    expect(heading()).toHaveFocus();
    expect(document.querySelector('[aria-live="polite"]')).toHaveTextContent(
      'Decision saved. 2 of 3: Bo Two'
    );
    fireEvent.keyDown(document.body, { key: 'j' });
    await waitFor(() =>
      expect(vi.mocked(decidePerformerProposal)).toHaveBeenLastCalledWith('library-1', 'b', 'merge')
    );
  });

  it('stays on the item shown when a decision is saved after the queue changed under it', async () => {
    vi.mocked(listPerformerProposals).mockImplementation(async (_library, query) =>
      query?.status === 'keep_separate'
        ? {
            total: 1,
            items: [
              proposal({
                id: 'x',
                status: 'keep_separate',
                performers: [
                  performer('x1', 'Xen Four', 's-x1'),
                  performer('x2', 'Xen Four', 't-x2'),
                ],
              }),
            ],
          }
        : threePairs()
    );
    const release = heldDecision();
    renderQueue();
    await screen.findByText('1 of 3');
    fireEvent.keyDown(document.body, { key: 'r' });
    await waitFor(() => expect(vi.mocked(decidePerformerProposal)).toHaveBeenCalledTimes(1));
    fireEvent.change(screen.getByRole('combobox', { name: 'Show' }), {
      target: { value: 'keep_separate' },
    });
    await waitFor(() => expect(heading()).toHaveTextContent('Xen Four'));
    await act(async () => release());
    await waitFor(() =>
      expect(document.querySelector('[aria-live="polite"]')).toHaveTextContent('Decision saved.')
    );
    expect(document.querySelector('[aria-live="polite"]')?.textContent).toBe('Decision saved.');
    expect(heading()).toHaveTextContent('Xen Four');
    expect(screen.getByRole('button', { name: /Reopen/ })).toBeEnabled();
  });

  it('decides with a shortcut, never while typing in a text field or choosing in a select', async () => {
    renderQueue();
    await screen.findByText('1 of 2');
    const search = document.createElement('input');
    search.type = 'search';
    document.body.append(search);
    try {
      fireEvent.keyDown(search, { key: 'r' });
      fireEvent.keyDown(search, { key: 'ArrowRight' });
      fireEvent.keyDown(screen.getByRole('combobox', { name: 'Show' }), { key: 'r' });
      fireEvent.keyDown(document.body, { key: 'r', metaKey: true });
      expect(vi.mocked(decidePerformerProposal)).not.toHaveBeenCalled();
      expect(heading()).toHaveTextContent('Bea Example');
      // Merge is refused for StashDB's two performers: its key does nothing either.
      fireEvent.keyDown(document.body, { key: 'j' });
      expect(vi.mocked(decidePerformerProposal)).not.toHaveBeenCalled();
      expect(screen.getByRole('button', { name: 'Not the same person' })).toHaveAttribute(
        'aria-keyshortcuts',
        'R'
      );
      fireEvent.keyDown(document.body, { key: 'r' });
      await waitFor(() =>
        expect(vi.mocked(decidePerformerProposal)).toHaveBeenCalledWith(
          'library-1',
          'twins',
          'not_same'
        )
      );
      await waitFor(() => expect(heading()).toHaveTextContent('Dee Example'));
      fireEvent.keyDown(document.body, { key: 'j' });
      await waitFor(() =>
        expect(vi.mocked(decidePerformerProposal)).toHaveBeenCalledWith(
          'library-1',
          'names',
          'merge'
        )
      );
    } finally {
      search.remove();
    }
  });

  // With the reason menu open, j on a focused reason checkbox merged
  // the person on screen. The menu's summary and checkboxes keep their keys; the queue's own
  // decision buttons and its item heading still take the shortcuts.
  it('never decides or moves on from a key pressed in the reason menu', async () => {
    renderQueue();
    await screen.findByText('1 of 2');
    fireEvent.keyDown(document.body, { key: 'ArrowRight' });
    await waitFor(() => expect(heading()).toHaveTextContent('Dee Example'));
    const checkbox = screen.getByRole('checkbox', { name: 'Same name only' });
    const summary = screen.getByText('Reasons: all').closest('summary');
    expect(summary).not.toBeNull();
    for (const target of [checkbox, summary!]) {
      target.focus();
      fireEvent.keyDown(target, { key: 'j' });
      fireEvent.keyDown(target, { key: 'r' });
      fireEvent.keyDown(target, { key: 'ArrowLeft' });
    }
    // A decision's request starts a few ticks after its key: wait them out before saying none was sent.
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(vi.mocked(decidePerformerProposal)).not.toHaveBeenCalled();
    expect(heading()).toHaveTextContent('Dee Example');

    fireEvent.keyDown(heading(), { key: 'ArrowLeft' });
    await waitFor(() => expect(heading()).toHaveTextContent('Bea Example'));
    fireEvent.keyDown(heading(), { key: 'ArrowRight' });
    await waitFor(() => expect(heading()).toHaveTextContent('Dee Example'));
    const merge = screen.getByRole('button', { name: 'Merge' });
    merge.focus();
    fireEvent.keyDown(merge, { key: 'j' });
    await waitFor(() =>
      expect(vi.mocked(decidePerformerProposal)).toHaveBeenCalledWith('library-1', 'names', 'merge')
    );
  });

  it('shows all competing StashDB candidates and points the reviewer to the scene credits', async () => {
    vi.mocked(listPerformerProposals).mockResolvedValue({
      total: 1,
      items: [
        proposal({
          id: 'ambiguous-credits',
          nameKeys: ['corinne'],
          corroborations: ['shared_scene'],
          contradictions: ['ambiguous_stashdb_performer'],
          stashdbPeople: [
            { externalId: 'right-id', url: '' },
            { externalId: 'other-id', url: '' },
          ],
          mergeable: false,
          performers: [
            performer('right', 'Corinne Right', 'right-id'),
            performer('source', 'Corinne', 'moving', {
              providerIds: [{ namespace: 'theporndb', externalId: 'moving' }],
            }),
          ],
        }),
      ],
    });
    renderQueue();
    expect(await screen.findByText('− Multiple StashDB performers match')).toBeVisible();
    expect(
      screen.getByText('Review the credits on each scene and re-home or split them.')
    ).toBeVisible();
    expect(screen.getByText('other-id')).toBeVisible();
    expect(screen.getByRole('button', { name: 'Merge' })).toBeDisabled();
    expect(screen.queryByText(/merge them on StashDB/)).not.toBeInTheDocument();
  });

  it('shows the contradicting and unconfirmed scene counts for a provider ID', async () => {
    renderPendingProviderMove();
    expect(await screen.findByText('10 agreeing · 2 contradicting · 20 unconfirmed')).toBeVisible();
  });

  it('says when a provider ID move was undone before', async () => {
    renderPendingProviderMove(true);
    expect(
      await screen.findByText('This move was undone before. It is only moved again with Move ID.')
    ).toBeVisible();
  });

  it('does not call a move undone when it was not', async () => {
    renderPendingProviderMove();
    expect(await screen.findByText('theporndb: moving')).toBeVisible();
    expect(screen.queryByText(/was undone before/)).not.toBeInTheDocument();
  });

  it('shows the provider ID and direction and only moves it after confirmation', async () => {
    renderPendingProviderMove();
    expect(await screen.findByText('Corinne One → Corinne Two')).toBeVisible();
    expect(screen.getByText('theporndb: moving')).toBeVisible();
    const decide = vi.mocked(decidePerformerProposal);
    const confirm = vi
      .spyOn(window, 'confirm')
      .mockReturnValueOnce(false)
      .mockReturnValueOnce(true);
    try {
      const move = screen.getByRole('button', { name: 'Move ID' });
      expect(move).toHaveAttribute('aria-keyshortcuts', 'M');
      fireEvent.keyDown(document.body, { key: 'm' });
      expect(decide).not.toHaveBeenCalled();
      fireEvent.click(move);
      // The click names the destination and IDs the item shows, so the server can refuse the
      // move when a re-check changed the item since this page was fetched.
      await waitFor(() =>
        expect(decide).toHaveBeenCalledWith('library-1', 'rehome', 'move_id', {
          destinationId: 'right',
          providerIds: [{ namespace: 'theporndb', externalId: 'moving' }],
        })
      );
      expect(screen.getByRole('button', { name: 'Keep provider ID in place' })).toBeTruthy();
    } finally {
      confirm.mockRestore();
    }
  });

  it('refetches the proposals after an out-of-date Move ID, and stays on the item', async () => {
    renderPendingProviderMove();
    const move = await screen.findByRole('button', { name: 'Move ID' });
    const list = vi.mocked(listPerformerProposals);
    const calls = list.mock.calls.length;
    vi.mocked(decidePerformerProposal).mockRejectedValueOnce(
      new VelvetSdkError('out of date', 'metadata_match_stale', { status: 409, method: 'POST' })
    );
    const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(true);
    try {
      fireEvent.click(move);
      await waitFor(() => expect(list.mock.calls.length).toBeGreaterThan(calls));
      expect(await screen.findByRole('alert')).toHaveTextContent(/A new check was queued/);
      expect(screen.getByText('1 of 1')).toBeVisible();
    } finally {
      confirm.mockRestore();
    }
  });

  it('makes the owner’s Aida case plain: the moving ID matches the full profile, not the stub', async () => {
    vi.mocked(listPerformerProposals).mockResolvedValue(aida());
    renderQueue();
    const moving = await screen.findByRole('region', {
      name: 'ThePornDB ID proposed to move: Aida',
    });
    const columns = screen.getAllByRole('region', { name: /: Aida$/ });
    expect(columns.map((column) => column.getAttribute('aria-label'))).toEqual([
      'Velvet record: Aida',
      'ThePornDB ID proposed to move: Aida',
      'Velvet record: Aida',
    ]);
    expect(within(moving).getByText('1988-04-01')).toBeVisible();
    expect(within(columns[0]).getByText('1988-04-01')).toBeVisible();
    expect(within(columns[0]).getByText('2008–2014')).toBeVisible();
    expect(within(columns[0]).getByText('14')).toBeVisible();
    expect(within(columns[0]).getByRole('link', { name: 'iafd.com' })).toHaveAttribute(
      'href',
      'https://www.iafd.com/person.rme/id=aida'
    );
    expect(within(columns[2]).getByText('(2014, 18videoz)')).toBeVisible();
    expect(
      within(moving).getByText('Same as Aida: Country, Birth date, Height (cm), Hair / eyes, Links')
    ).toBeVisible();
    expect(within(moving).getByText('Nothing in common with Aida')).toBeVisible();
    // A stub's unknown birth date is not a difference; its black hair is.
    const hair = within(columns[2]).getByText('Black / ?');
    expect(hair.closest('mark')).not.toBeNull();
    expect(within(columns[0]).getByText('1988-04-01').closest('mark')).toBeNull();
    // IDs are shortened to eight characters, each with its provider page and a copy button.
    const short = within(moving).getByRole('link', { name: 'Open 80abd86c on ThePornDB' });
    expect(short).toHaveTextContent('80abd86c');
    expect(short).toHaveAttribute('title', '80abd86c-0000-4000-8000-000000000000');
    const writeText = vi.fn(async () => undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
    fireEvent.click(
      within(moving).getByRole('button', {
        name: 'Copy the ThePornDB ID 80abd86c-0000-4000-8000-000000000000',
      })
    );
    expect(writeText).toHaveBeenCalledWith('80abd86c-0000-4000-8000-000000000000');
    expect(await within(moving).findByText('Copied')).toBeVisible();
    // The shared scene is the evidence, with which provider credits whom.
    const scene = screen.getByRole('link', { name: 'Shared Scene' });
    expect(scene).toHaveAttribute('href', '/scene/scene-shared?library=library-1');
    expect(screen.getByText('StashDB credits Aida (4b698998), held by Aida')).toBeVisible();
    expect(screen.getByText('ThePornDB credits Aida (80abd86c), held by Aida')).toBeVisible();
  });

  // The owner's Aida case as the server now decides it: the moving ID's own profile
  // agrees with its current record and the stub has nothing to match, so nothing is proposed.
  it('explains a provider ID that stays with the profile it matches, and offers no move', async () => {
    renderPendingProviderMove(undefined, {
      profileVerdict: 'stays',
      profileEvidence: [
        {
          field: 'birth_date',
          record: 'source',
          agrees: true,
          value: '1988-04-01',
          other: '1988-04-01',
        },
        {
          field: 'iafd_url',
          record: 'source',
          agrees: true,
          value: 'iafd.com/person.rme/id=aida',
          other: 'iafd.com/person.rme/id=aida',
        },
      ],
    });
    expect(
      await screen.findByText(
        /Its own profile agrees strongly with its current record, and the proposed record shows no strong agreement and no conflict/
      )
    ).toHaveTextContent(
      'StashDB likely lists this person twice. The fix is a merge edit on StashDB.'
    );
    expect(screen.getByText('Birth date: matches the current record (1988-04-01)')).toBeVisible();
    expect(
      screen.getByText('IAFD: matches the current record (iafd.com/person.rme/id=aida)')
    ).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Move ID' })).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Keep provider ID in place' })
    ).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Later' })).toBeVisible();
  });

  it('says why a provider ID move is blocked, and leaves Move ID to the owner', async () => {
    renderPendingProviderMove(undefined, {
      profileVerdict: 'blocked',
      profileEvidence: [
        {
          field: 'birth_date',
          record: 'destination',
          agrees: false,
          value: '1995-03-04',
          other: '1990-01-01',
        },
        { field: 'country', record: 'destination', agrees: true, value: 'US', other: 'US' },
      ],
    });
    expect(
      await screen.findByText(
        'Its own profile conflicts with the proposed record, so it is never moved automatically.'
      )
    ).toBeVisible();
    expect(
      screen.getByText('Birth date: 1995-03-04 on this ID, 1990-01-01 on the proposed record')
    ).toBeVisible();
    expect(screen.getByText('Country: matches the proposed record (US)')).toBeVisible();
    expect(screen.getByRole('button', { name: 'Move ID' })).toBeVisible();
    expect(screen.getByRole('button', { name: 'Keep provider ID in place' })).toBeVisible();
  });

  it('says when a provider ID move is blocked by its current record', async () => {
    renderPendingProviderMove(undefined, {
      profileVerdict: 'blocked',
      profileEvidence: [
        {
          field: 'birth_date',
          record: 'source',
          agrees: false,
          value: '1995-03-04',
          other: '1990-01-01',
        },
        { field: 'country', record: 'destination', agrees: false, value: 'US', other: 'CA' },
      ],
    });
    expect(
      await screen.findByText(
        'Its own profile conflicts with its current record, so it is never moved automatically.'
      )
    ).toBeVisible();
    expect(
      screen.getByText('Birth date: 1995-03-04 on this ID, 1990-01-01 on the current record')
    ).toBeVisible();
  });

  // One record may both agree and conflict on a field (two of its IDs give it differently): both
  // lines show, each its own row (the two shared a React key).
  it('lists an agreeing and a conflicting line of the same field', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    try {
      renderPendingProviderMove(undefined, {
        profileVerdict: 'blocked',
        profileEvidence: [
          {
            field: 'birth_date',
            record: 'source',
            agrees: true,
            value: '1995-03-04',
            other: '1995-03-04',
          },
          {
            field: 'birth_date',
            record: 'source',
            agrees: false,
            value: '1995-03-04',
            other: '1980-01-01',
          },
        ],
      });
      expect(
        await screen.findByText('Birth date: matches the current record (1995-03-04)')
      ).toBeVisible();
      expect(
        screen.getByText('Birth date: 1995-03-04 on this ID, 1980-01-01 on the current record')
      ).toBeVisible();
      expect(consoleError.mock.calls.some((call) => String(call[0]).includes('same key'))).toBe(
        false
      );
    } finally {
      consoleError.mockRestore();
    }
  });

  // Each provider ID is decided on its own: Move ID moves the IDs that may move,
  // and the server answers which stayed.
  it('offers Move ID for the IDs that do not stay, and says which stayed', async () => {
    const move = (namespace: string, externalId: string, extra: Partial<ProviderIdMove>) => ({
      namespace,
      externalId,
      sourceId: 'source',
      destinationId: 'right',
      agreeingScenes: 3,
      disagreeingScenes: 0,
      contradictingScenes: 1,
      unconfirmedScenes: 0,
      ...extra,
    });
    vi.mocked(listPerformerProposals).mockResolvedValue({
      total: 1,
      items: [
        proposal({
          id: 'rehome',
          reason: 'provider_id_rehome',
          mergeable: false,
          performers: [
            performer('source', 'Corinne One', 's-1'),
            performer('right', 'Corinne Two', 'right-id'),
          ],
          providerIdMoves: [
            move('theporndb', 'moving', { profileVerdict: 'stays' }),
            move('fansdb', 'fans', {}),
          ],
        }),
      ],
    });
    renderQueue();
    const button = await screen.findByRole('button', { name: 'Move ID' });
    expect(
      screen.queryByRole('button', { name: 'Keep provider ID in place' })
    ).not.toBeInTheDocument();
    const decide = vi.mocked(decidePerformerProposal);
    decide.mockRejectedValueOnce(
      new VelvetSdkError(
        'stays',
        'performer_provider_id_stays',
        { status: 409, method: 'POST' },
        {
          stayedProviderIds: [{ namespace: 'theporndb', externalId: 'moving' }],
          movedProviderIds: [{ namespace: 'fansdb', externalId: 'fans' }],
        }
      )
    );
    const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(true);
    try {
      fireEvent.click(button);
      expect(confirm).toHaveBeenCalledWith(
        'Move the listed provider IDs that do not stay with their current record, and update their scene credits?'
      );
      await waitFor(() =>
        expect(decide).toHaveBeenCalledWith('library-1', 'rehome', 'move_id', {
          destinationId: 'right',
          providerIds: [
            { namespace: 'theporndb', externalId: 'moving' },
            { namespace: 'fansdb', externalId: 'fans' },
          ],
        })
      );
      expect(await screen.findByRole('alert')).toHaveTextContent(
        'The other provider IDs were moved. An ID whose own profile matches its current record stays where it is.'
      );
    } finally {
      confirm.mockRestore();
    }
  });

  it('shows every StashDB performer of a one-record split as its own column, by its own profile', async () => {
    vi.mocked(listPerformerProposals).mockResolvedValue({
      total: 1,
      items: [
        proposal({
          id: 'split',
          kind: 'split',
          reason: 'ambiguous_split',
          contradictions: ['stashdb_people_differ'],
          mergeable: false,
          stashdbPeople: [
            { externalId: 'a02ac289', url: 'https://stashdb.org/performers/a02ac289' },
            { externalId: '4b698998', url: 'https://stashdb.org/performers/4b698998' },
            { externalId: 'c0ffee00', url: '' },
          ],
          performers: [
            performer('aida', 'Aida', 'a02ac289', {
              providerIds: [
                {
                  namespace: 'stashdb',
                  externalId: 'a02ac289',
                  url: 'https://stashdb.org/performers/a02ac289',
                },
                {
                  namespace: 'stashdb',
                  externalId: '4b698998',
                  url: 'https://stashdb.org/performers/4b698998',
                },
                { namespace: 'theporndb', externalId: '80abd86c' },
              ],
              providerProfiles: [
                {
                  namespace: 'stashdb',
                  externalId: 'a02ac289',
                  url: 'https://stashdb.org/performers/a02ac289',
                  profile: {
                    name: 'Aida',
                    disambiguation: 'RU',
                    birthDate: '1988-04-01',
                    country: 'RU',
                    akaCount: 14,
                    links: [],
                    studios: ['Studio A'],
                    sceneCount: 5,
                  },
                },
                {
                  namespace: 'stashdb',
                  externalId: '4b698998',
                  profile: {
                    name: 'Aida',
                    disambiguation: '2014, 18videoz',
                    hairColor: 'BLACK',
                    akaCount: 0,
                    links: [],
                    studios: ['18videoz'],
                    sceneCount: 1,
                  },
                },
                {
                  namespace: 'theporndb',
                  externalId: '80abd86c',
                  profile: { name: 'Aida', akaCount: 0, links: [], studios: [] },
                },
              ],
            }),
          ],
          scenes: [
            {
              id: 'contested',
              title: 'Contested Scene',
              credits: [
                { provider: 'stashdb', namespace: 'stashdb', externalId: 'a02ac289', name: 'Aida' },
                { provider: 'stashdb', namespace: 'stashdb', externalId: '4b698998', name: 'Aida' },
              ],
            },
          ],
        }),
      ],
    });
    summaries.mockResolvedValueOnce({
      items: [
        {
          requestedId: 'contested',
          scene: { libraryId: 'other', id: 'wrong', contentType: 'scene', title: 'Other Library' },
        },
        {
          requestedId: 'contested',
          scene: {
            libraryId: 'library-1',
            id: 'contested',
            contentType: 'film',
            title: 'Contested Film',
          },
        },
      ],
    });
    renderQueue();
    const columns = await screen.findAllByRole('region', { name: /^StashDB person: / });
    for (const column of columns.slice(0, 2)) {
      expect(await within(column).findByRole('link', { name: 'Contested Film' })).toHaveAttribute(
        'href',
        '/film/contested?library=library-1'
      );
    }
    expect(within(columns[2]).queryByRole('link', { name: 'Contested Film' })).toBeNull();
    expect(summaries).toHaveBeenCalledTimes(1);
    expect(columns).toHaveLength(3);
    expect(within(columns[0]).getByText('(RU)')).toBeVisible();
    expect(within(columns[0]).getByText('1988-04-01')).toBeVisible();
    expect(within(columns[0]).getByText('5')).toBeVisible();
    expect(within(columns[0]).getByText('Studio A')).toBeVisible();
    expect(within(columns[1]).getByText('(2014, 18videoz)')).toBeVisible();
    expect(within(columns[1]).getByText('1')).toBeVisible();
    expect(
      within(columns[1]).getByRole('link', { name: 'Open 4b698998 on StashDB' })
    ).toHaveAttribute('href', 'https://stashdb.org/performers/4b698998');
    // A StashDB person with no profile of its own still has its column, its provider ID unlinked,
    // named by its ID: never by the record's name, which is the other person's.
    expect(columns[2]).toHaveAccessibleName('StashDB person: c0ffee00');
    expect(within(columns[2]).getAllByText('c0ffee00')[0]).toBeVisible();
    expect(within(columns[2]).queryByRole('link', { name: 'Open c0ffee00 on StashDB' })).toBeNull();
    expect(screen.getByText('Also on this record: ThePornDB 80abd86c')).toBeVisible();
    expect(screen.getByText('Credits two StashDB people')).toBeVisible();
    expect(screen.getByRole('button', { name: 'Not the same person: split' })).toHaveAttribute(
      'aria-keyshortcuts',
      'S'
    );
    expect(screen.queryByRole('button', { name: 'Merge' })).toBeNull();
    fireEvent.keyDown(document.body, { key: 's' });
    await waitFor(() =>
      expect(vi.mocked(decidePerformerProposal)).toHaveBeenCalledWith(
        'library-1',
        'split',
        'not_same'
      )
    );
  });

  // A decided pair can be reopened; a decided split cannot (the server refuses it): it is undone
  // with "Join again" on the performer's page.
  it('offers Reopen for a decided pair, not for a decided split', async () => {
    vi.mocked(listPerformerProposals).mockImplementation(async (_library, params) =>
      params?.status === 'keep_separate'
        ? {
            total: 2,
            items: [
              proposal({
                id: 'decided-pair',
                reason: 'name_only',
                status: 'keep_separate',
                performers: [
                  performer('e', 'Eve Example', 's-5'),
                  performer('f', 'Eve Example', 's-6'),
                ],
              }),
              proposal({
                id: 'decided-split',
                kind: 'split',
                reason: 'ambiguous_split',
                status: 'keep_separate',
                contradictions: ['stashdb_people_differ'],
                stashdbPeople: [
                  { externalId: 's-7', url: 'https://box.example/performers/s-7' },
                  { externalId: 's-8', url: 'https://box.example/performers/s-8' },
                  { externalId: 's-9', url: '' },
                ],
                mergeable: false,
                performers: [
                  performer('g', 'Gil Example', 's-7', {
                    providerIds: [
                      {
                        namespace: 'stashdb',
                        externalId: 's-7',
                        url: 'https://box.example/performers/s-7',
                      },
                    ],
                  }),
                ],
              }),
            ],
          }
        : { total: 0, items: [] }
    );
    renderQueue();
    fireEvent.change(await screen.findByRole('combobox', { name: 'Show' }), {
      target: { value: 'keep_separate' },
    });
    expect(await screen.findByRole('button', { name: 'Reopen' })).toHaveAttribute(
      'aria-keyshortcuts',
      'O'
    );
    expect(screen.queryByRole('button', { name: 'Later' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Next' }));
    await waitFor(() => expect(heading()).toHaveTextContent('Gil Example'));
    expect(screen.queryByRole('button', { name: 'Reopen' })).toBeNull();
    for (const id of ['s-7', 's-8']) {
      const link = screen.getByRole('link', { name: `Open ${id} on StashDB` });
      expect(link).toHaveAttribute('href', `https://box.example/performers/${id}`);
      expect(link).toHaveAttribute('target', '_blank');
      expect(link).toHaveAttribute('rel', 'noopener noreferrer');
    }
    expect(screen.getAllByText('s-9')[0]).toBeVisible();
    expect(screen.queryByRole('link', { name: 'Open s-9 on StashDB' })).toBeNull();
  });

  // Every reason is shown by default, name-only pairs included; an administrator includes or
  // excludes each in one filter menu, and this browser remembers the choice.
  // On a phone, where Show and Reasons share a line, the menu was
  // anchored to its button and ran off the side of the screen. On a narrow screen it spans the
  // controls' full-width row, end to end; from the small breakpoint up it sits under its button.
  it('keeps the reason menu inside the screen on a narrow one', async () => {
    renderQueue();
    await screen.findByText('1 of 2');
    const menu = screen.getByRole('group', { name: 'Reasons to show' });
    const details = menu.closest('details') as HTMLElement;
    const row = details.parentElement as HTMLElement;
    expect(row.className.split(' ')).toContain('relative');
    expect(details.className.split(' ')).not.toContain('relative');
    expect(details.className.split(' ')).toContain('sm:relative');
    const classes = menu.className.split(' ');
    expect(classes).toEqual(
      expect.arrayContaining(['absolute', 'start-0', 'end-0', 'sm:end-auto'])
    );
    expect(classes.filter((name) => /^w-/.test(name))).toEqual([]);
  });

  it('shows every reason by default and remembers which ones the admin excluded', async () => {
    vi.mocked(listPerformerProposals).mockImplementation(async () => ({ total: 0, items: [] }));
    const view = renderQueue();
    expect(await screen.findByText('Reasons: all')).toBeVisible();
    const nameOnly = screen.getByRole('checkbox', { name: 'Same name only' });
    expect(nameOnly).toBeChecked();
    await waitFor(() =>
      expect(vi.mocked(listPerformerProposals)).toHaveBeenLastCalledWith(
        'library-1',
        expect.objectContaining({ reasons: undefined }),
        expect.anything()
      )
    );
    fireEvent.click(nameOnly);
    await waitFor(() =>
      expect(vi.mocked(listPerformerProposals)).toHaveBeenLastCalledWith(
        'library-1',
        expect.objectContaining({
          reasons: expect.not.arrayContaining(['name_only']) as unknown as string[],
        }),
        expect.anything()
      )
    );
    expect(screen.getByText('Reasons: 6 of 7')).toBeVisible();
    view.unmount();
    renderQueue();
    expect(await screen.findByRole('checkbox', { name: 'Same name only' })).not.toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'StashDB lists two performers' })).toBeChecked();
  });

  it('includes provider ID reviews when opening an older saved filter', async () => {
    window.localStorage.setItem(
      'velvet.possibleSamePerformers.reasons',
      JSON.stringify(['stashdb_people_differ'])
    );
    vi.mocked(listPerformerProposals).mockResolvedValue({ total: 0, items: [] });
    renderQueue();
    expect(await screen.findByRole('checkbox', { name: 'Provider ID needs review' })).toBeChecked();
    expect(screen.getByRole('checkbox', { name: 'Same name only' })).not.toBeChecked();
  });

  it('still filters when this browser cannot store the choice', async () => {
    const getItem = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    const setItem = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    try {
      vi.mocked(listPerformerProposals).mockResolvedValue({ total: 0, items: [] });
      renderQueue();
      const nameOnly = await screen.findByRole('checkbox', { name: 'Same name only' });
      fireEvent.click(nameOnly);
      expect(nameOnly).not.toBeChecked();
    } finally {
      getItem.mockRestore();
      setItem.mockRestore();
    }
  });
  // A stays card: every ID stays, so the server sends a fingerprint and the card
  // offers Seen (recorded on the server) and Hide for now (this queue only) in place of Later.
  describe('a stays card', () => {
    const fingerprint = 'f'.repeat(64);
    const staysCard = (id = 'stays') =>
      proposal({
        id,
        reason: 'provider_id_rehome',
        mergeable: false,
        staysFingerprint: fingerprint,
        performers: [
          performer('source', 'Corinne One', 's-1'),
          performer('right', 'Corinne Two', 'right-id'),
        ],
        providerIdMoves: [
          {
            namespace: 'theporndb',
            externalId: 'moving',
            sourceId: 'source',
            destinationId: 'right',
            agreeingScenes: 1,
            disagreeingScenes: 0,
            contradictingScenes: 0,
            unconfirmedScenes: 2,
            profileVerdict: 'stays',
          },
        ],
      });
    const other = () =>
      proposal({
        id: 'other',
        nameKeys: ['dee example'],
        performers: [performer('c', 'Dee Example', 's-3'), performer('d', 'Dee Example', 's-4')],
      });

    it('surfaces current TMDB evidence without offering a bulk decision on the pair', async () => {
      const item = {
        ...other(),
        reason: 'name_only' as const,
        corroborations: ['stashdb_links_tmdb_person'],
      };
      vi.mocked(listPerformerProposals).mockResolvedValue({ total: 1, items: [item] });
      renderQueue();
      expect(await screen.findByText(/StashDB links to this TMDB person/)).toBeVisible();
      expect(screen.queryByRole('checkbox', { name: /Select .* to mark as seen/ })).toBeNull();
      expect(decidePerformerProposal).not.toHaveBeenCalled();
    });

    it('requires confirmation and only marks selected stays cards with their own evidence', async () => {
      const second = { ...staysCard('second'), staysFingerprint: 'a'.repeat(64) };
      vi.mocked(listPerformerProposals).mockResolvedValue({
        total: 3,
        items: [staysCard(), second, other()],
      });
      renderQueue();
      const boxes = await screen.findAllByRole('checkbox', { name: /Select .* to mark as seen/ });
      expect(boxes).toHaveLength(2);
      boxes.forEach((box) => fireEvent.click(box));
      const confirm = vi
        .spyOn(window, 'confirm')
        .mockReturnValueOnce(false)
        .mockReturnValueOnce(true);
      try {
        const button = screen.getByRole('button', { name: 'Mark selected as seen (2)' });
        fireEvent.click(button);
        expect(markPerformerProposalSeen).not.toHaveBeenCalled();
        fireEvent.click(button);
        await waitFor(() => expect(markPerformerProposalSeen).toHaveBeenCalledTimes(2));
        expect(markPerformerProposalSeen).toHaveBeenNthCalledWith(
          1,
          'library-1',
          'stays',
          fingerprint
        );
        expect(markPerformerProposalSeen).toHaveBeenNthCalledWith(
          2,
          'library-1',
          'second',
          second.staysFingerprint
        );
        expect(decidePerformerProposal).not.toHaveBeenCalled();
      } finally {
        confirm.mockRestore();
      }
    });

    it('stops on stale evidence and keeps the remaining reviews selected', async () => {
      vi.mocked(listPerformerProposals).mockResolvedValue({
        total: 2,
        items: [staysCard(), staysCard('second')],
      });
      vi.mocked(markPerformerProposalSeen).mockRejectedValueOnce(new Error('stale'));
      renderQueue();
      const boxes = await screen.findAllByRole('checkbox', { name: /Select .* to mark as seen/ });
      boxes.forEach((box) => fireEvent.click(box));
      const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(true);
      try {
        fireEvent.click(screen.getByRole('button', { name: 'Mark selected as seen (2)' }));
        expect(await screen.findByRole('alert')).toHaveTextContent('Stopped before all reviews');
        expect(markPerformerProposalSeen).toHaveBeenCalledTimes(1);
        expect(boxes[1]).toBeChecked();
      } finally {
        confirm.mockRestore();
      }
    });

    it('offers Seen first and a quieter Hide for now, and no decision', async () => {
      vi.mocked(listPerformerProposals).mockResolvedValue({ total: 1, items: [staysCard()] });
      renderQueue();
      const seen = await screen.findByRole('button', { name: /^Seen/ });
      const hide = screen.getByRole('button', { name: /^Hide for now/ });
      const buttons = screen.getAllByRole('button', { name: /^(Seen|Hide for now)/ });
      expect(buttons).toEqual([seen, hide]);
      expect(seen.className).toContain('bg-crimson-600');
      expect(hide.className).not.toContain('bg-crimson-600');
      expect(screen.getByText(/there is nothing to decide/)).toHaveTextContent(
        'it moves and merges nothing'
      );
      for (const name of ['Later', 'Move ID', 'Keep provider ID in place']) {
        expect(screen.queryByRole('button', { name })).not.toBeInTheDocument();
      }
    });

    it('records Seen with the fingerprint shown, then refetches without the card', async () => {
      vi.mocked(listPerformerProposals)
        .mockResolvedValueOnce({ total: 2, items: [staysCard(), other()] })
        .mockResolvedValue({ total: 1, items: [other()] });
      renderQueue();
      fireEvent.click(await screen.findByRole('button', { name: /^Seen/ }));
      await waitFor(() =>
        expect(markPerformerProposalSeen).toHaveBeenCalledWith('library-1', 'stays', fingerprint)
      );
      await waitFor(() => expect(heading()).toHaveTextContent('1 of 1'));
      expect(heading()).toHaveTextContent('Dee Example');
      expect(decidePerformerProposal).not.toHaveBeenCalled();
    });

    it('says when the card changed since it was shown', async () => {
      vi.mocked(listPerformerProposals).mockResolvedValue({ total: 1, items: [staysCard()] });
      vi.mocked(markPerformerProposalSeen).mockRejectedValueOnce(
        new VelvetSdkError('changed', 'metadata_match_stale', { status: 409, method: 'POST' })
      );
      renderQueue();
      fireEvent.click(await screen.findByRole('button', { name: /^Seen/ }));
      expect(await screen.findByRole('alert')).toHaveTextContent(
        'This card changed since it was shown. Review it again.'
      );
    });

    it('hides the card for now without recording anything, until the queue loads again', async () => {
      vi.mocked(listPerformerProposals).mockResolvedValue({
        total: 2,
        items: [staysCard(), other()],
      });
      const { unmount } = renderQueue();
      expect(await screen.findByRole('heading', { level: 2 })).toHaveTextContent('1 of 2');
      fireEvent.keyDown(document, { key: 'h' });
      await waitFor(() => expect(heading()).toHaveTextContent('1 of 1'));
      expect(heading()).toHaveTextContent('Dee Example');
      const queue = screen.getByRole('navigation', { name: 'Review queue' });
      expect(within(queue).queryByText('Corinne One · Corinne Two')).not.toBeInTheDocument();
      expect(markPerformerProposalSeen).not.toHaveBeenCalled();
      expect(decidePerformerProposal).not.toHaveBeenCalled();

      unmount();
      renderQueue();
      expect(await screen.findByRole('heading', { level: 2 })).toHaveTextContent('1 of 2');
      expect(heading()).toHaveTextContent('Corinne One · Corinne Two');
    });
  });
});
