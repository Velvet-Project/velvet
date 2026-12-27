import React from 'react';
import { render, screen } from '@testing-library/react';
import { HeartIcon } from '@heroicons/react/24/outline';
import { describe, expect, it, onTestFinished, vi } from 'vitest';
import FeaturedCategoryGrid from '../FeaturedCategoryGrid';

const { useQuery, settings } = vi.hoisted(() => ({
  useQuery: vi.fn(),
  settings: { contentCategory: 'all', excludedEntities: { tags: [] as unknown[] } },
}));
vi.mock('@tanstack/react-query', async (original) => ({
  ...(await original<typeof import('@tanstack/react-query')>()),
  useQuery,
}));
vi.mock('@tanstack/react-router', () => ({
  Link: ({
    to,
    ...props
  }: React.AnchorHTMLAttributes<HTMLAnchorElement> & {
    to: string;
    search?: unknown;
  }) => {
    delete props.search;
    return <a href={to} {...props} />;
  },
}));
vi.mock('../../../../app/context/SettingsProvider', () => ({
  useSettings: () => settings,
}));
vi.mock('../../../../app/context/ClientPolicyProvider', () => ({
  useClientPolicy: () => ({ imagesAllowed: true }),
  useScopedClientPolicy: () => ({ imagesAllowed: true }),
}));

describe('featured category tiles', () => {
  it('leave out the ones a blocked tag names, and the section when none is left', () => {
    const items = ['Kissing', 'Sailing'].map((name) => ({
      tagId: name,
      name,
      cover: null,
      // A family stays when only another of its tags is blocked: Scenes leaves that one out.
      tagIds: [name, `${name} variant`],
      sceneCount: 2,
    }));
    useQuery.mockReturnValue({ data: { items, computedAt: '2026-03-01' } });
    const block = (...ids: string[]) => {
      settings.excludedEntities = { tags: ids.map((id) => ({ id, name: id })) };
    };
    onTestFinished(() => block());

    block('Kissing', 'Sailing variant');
    const view = render(<FeaturedCategoryGrid libraryId="library" />);
    expect(screen.getAllByRole('link').map((link) => link.getAttribute('aria-label'))).toEqual([
      'Sailing, 2 scenes',
    ]);
    block('Kissing', 'Sailing');
    view.rerender(<FeaturedCategoryGrid libraryId="library" />);
    expect(view.container).toBeEmptyDOMElement();
  });
});

describe('featured category tile artwork', () => {
  it('uses the tag glyph or a stable monogram when Core supplies no cover', () => {
    const artworkUrl = '/api/v1/libraries/library/generated-assets/cover/content';
    const items = [
      { tagId: 'tag-1', name: 'Kissing', cover: null },
      { tagId: 'tag-2', name: 'Équilibre', cover: null },
      { tagId: 'tag-3', name: 'Équilibre', cover: null },
      { tagId: 'tag-4', name: 'Sailing', cover: { sceneId: 'sailing', artworkUrl } },
    ].map((item) => ({ ...item, tagIds: [item.tagId], sceneCount: 2 }));
    useQuery.mockReturnValue({ data: { items, computedAt: '2026-03-01' } });

    const { container: heart } = render(<HeartIcon />);
    const view = render(<FeaturedCategoryGrid libraryId="library" />);
    const kissing = screen.getByRole('link', { name: 'Kissing, 2 scenes' });
    expect(kissing.querySelector('svg path')?.getAttribute('d')).toBe(
      heart.querySelector('svg path')?.getAttribute('d')
    );
    expect(kissing.querySelector('img')).toBeNull();
    expect(kissing.querySelector('svg')).toHaveAttribute('aria-hidden', 'true');

    const monograms = screen.getAllByText('É', { exact: true });
    const tint = (letter: HTMLElement) => letter.parentElement?.style.backgroundImage;
    const originalTint = tint(monograms[0]);
    expect(originalTint).toMatch(/^linear-gradient\(/);
    expect(tint(monograms[1])).not.toBe(originalTint);
    view.rerender(<FeaturedCategoryGrid libraryId="another-library" />);
    expect(tint(screen.getAllByText('É', { exact: true })[0])).toBe(originalTint);

    const sailing = screen.getByRole('link', { name: 'Sailing, 2 scenes' });
    expect(sailing.querySelector('img')).toHaveAttribute('src', artworkUrl);
    expect(sailing.querySelector('svg')).toBeNull();
  });
});
