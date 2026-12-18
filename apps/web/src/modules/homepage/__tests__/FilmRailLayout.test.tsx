import React from 'react';
import { render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { homeCardLayout, homeColumns } from '../../../app/pages/homepageRail';
import { titleRail } from '../components/FilmRails';

vi.mock('../../../components/SceneCard', () => ({ default: () => <span>Test film</span> }));
vi.mock('@tanstack/react-router', () => ({
  Link: ({
    children,
    to,
    search,
  }: {
    children: React.ReactNode;
    to: string;
    search: { library: string };
  }) => <a href={to + '?library=' + search.library}>{children}</a>,
}));

it('fits two rows of six verticals in a full desktop section', () => {
  expect(homeColumns('vertical', false, false)).toBe(2);
  expect(homeColumns('vertical', true, false)).toBe(4);
  expect(homeColumns('vertical', true, true)).toBe(6);
  expect(homeCardLayout('vertical')).toContain('lg:[--home-columns:6]');
});

it.each([
  ['small', 2, 4, 4],
  ['medium', 2, 3, 4],
  ['large', 1, 2, 3],
] as const)(
  'shares scene column counts at every width for %s wide films',
  (size, phone, tablet, desktop) => {
    expect([
      homeColumns(size, false, false),
      homeColumns(size, true, false),
      homeColumns(size, true, true),
    ]).toEqual([phone, tablet, desktop]);
    render(
      titleRail(
        'Films',
        [{ id: '1', libraryId: 'archive', title: 'Test film', contentType: 'film' }],
        'archive',
        size,
        undefined,
        true
      )
    );
    expect(screen.getByRole('list')).toHaveClass(
      'grid',
      'home-cards',
      `[--home-columns:${phone}]`,
      `md:[--home-columns:${tablet}]`,
      `lg:[--home-columns:${desktop}]`
    );
    expect(screen.getByRole('listitem')).not.toHaveClass('snap-start');
    expect(screen.getByRole('link')).toHaveAttribute('href', '/films?library=archive');
  }
);

it('keeps the explicit poster layout separate', () => {
  render(
    titleRail(
      'Films',
      [{ id: '1', libraryId: 'archive', title: 'Test film', contentType: 'film' }],
      'archive',
      'large'
    )
  );
  expect(screen.getByRole('list')).toHaveClass('grid-cols-2');
  expect(screen.getByRole('list')).not.toHaveClass('home-cards');
  expect(screen.getByRole('listitem')).not.toHaveClass('snap-start');
});
