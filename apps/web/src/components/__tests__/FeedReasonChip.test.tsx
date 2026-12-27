import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { vi } from 'vitest';
import FeedReasonChip from '../FeedReasonChip';
import { LinguiAppProvider, useAppLocale } from '../../i18n/LinguiAppProvider';
import type { FeedReason } from '../../utils/recommendations';

const reason: FeedReason = { type: 'recommendation', because: 'Earlier scene' };

const cases: Array<[FeedReason, string]> = [
  [{ type: 'new_release' }, 'New Release'],
  [{ type: 'recommendation', because: 'Scene ABC' }, 'Because you watched Scene ABC'],
  [{ type: 'studio_new', studioName: 'Studio One' }, 'New from Studio One'],
  [{ type: 'followed_studio', studioName: 'Studio One' }, 'Because you follow Studio One'],
  [{ type: 'performer_pick', performerName: 'Performer One' }, 'More with Performer One'],
  [{ type: 'discovery' }, 'Discover'],
  [{ type: 'trending' }, 'Trending'],
];

describe('FeedReasonChip', () => {
  it.each(cases)('discloses the supplied %j reason only when opened', async (reason, text) => {
    render(<FeedReasonChip reason={reason} />);
    expect(screen.queryByRole('tooltip')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Why this scene?' }));
    expect(await screen.findByText(text)).toBeVisible();
  });

  it('shows actual matching factors without claiming personal viewing history', async () => {
    render(
      <FeedReasonChip
        reason={{
          type: 'similar',
          performers: ['Co-star One'],
          studios: ['Studio Two'],
          tags: ['Tag Three'],
        }}
      />
    );
    fireEvent.click(screen.getByRole('button', { name: 'Why this scene?' }));
    const panel = await screen.findByRole('region', { name: 'Why this scene?' });
    expect(panel).toHaveTextContent('Shared co-starsCo-star One');
    expect(panel).toHaveTextContent('Shared studiosStudio Two');
    expect(panel).toHaveTextContent('Shared tagsTag Three');
    expect(panel).not.toHaveTextContent('you watched');
  });

  it('keeps film feedback in the menu until collapsed', () => {
    const onVote = vi.fn();
    render(<FeedReasonChip reason={reason} isFilm vote="more" onVote={onVote} />);
    const trigger = screen.getByRole('button', { name: 'Why this film?' });
    expect(screen.queryByText('Because you watched Earlier scene')).toBeNull();
    fireEvent.click(trigger);
    expect(screen.getByRole('region', { name: 'Why this film?' })).toHaveTextContent(
      'Because you watched Earlier scene'
    );
    fireEvent.click(screen.getByRole('button', { name: 'Like this recommendation' }));
    expect(onVote).toHaveBeenCalledWith('remove');
    fireEvent.click(screen.getByRole('button', { name: 'Dislike this recommendation' }));
    expect(onVote).toHaveBeenCalledWith('dismiss');
    fireEvent.click(trigger);
    expect(screen.queryByRole('region')).toBeNull();
  });
  it('updates the disclosure after switching locale', async () => {
    const reason: FeedReason = { type: 'discovery' };
    const LocaleButton = () => {
      const { setLocale } = useAppLocale();
      return <button onClick={() => void setLocale('fr')}>French</button>;
    };
    render(
      <LinguiAppProvider>
        <LocaleButton />
        <FeedReasonChip reason={reason} />
      </LinguiAppProvider>
    );
    expect(screen.getByRole('button', { name: 'Why this scene?' })).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: 'French' }));
    expect(await screen.findByRole('button', { name: 'Pourquoi cette scène\u00a0?' })).toBeVisible();
  });

  it('renders nothing without recommendation evidence', () => {
    render(<FeedReasonChip />);
    expect(screen.queryByRole('button')).toBeNull();
  });
});
