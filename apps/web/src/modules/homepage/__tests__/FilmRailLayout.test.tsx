import React from 'react';
import { render, screen } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { filmRail } from '../components/FilmRails';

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

it.each([
  ['small', 2, 4, 6],
  ['medium', 2, 3, 4],
  ['large', 1, 2, 3],
] as const)(
  'shares scene column counts at every width for %s wide films',
  (size, phone, tablet, desktop) => {
    render(
      filmRail(
        'Films',
        [{ id: '1', libraryId: 'archive', title: 'Test film', contentType: 'film' }],
        'archive',
        size,
        undefined,
        true
      )
    );
    expect(screen.getByRole('list')).toHaveClass(
      'flex',
      'overflow-x-auto',
      'md:grid',
      'md:overflow-visible',
      'home-cards',
      `[--home-columns:${phone}]`,
      `md:[--home-columns:${tablet}]`,
      `lg:[--home-columns:${desktop}]`
    );
    expect(screen.getByRole('listitem')).toHaveClass('snap-start');
    expect(screen.getByRole('link')).toHaveAttribute('href', '/films?library=archive');
  }
);

it('keeps the explicit poster layout separate', () => {
  render(
    filmRail(
      'Films',
      [{ id: '1', libraryId: 'archive', title: 'Test film', contentType: 'film' }],
      'archive',
      'large'
    )
  );
  expect(screen.getByRole('list')).toHaveClass('md:grid-cols-2');
  expect(screen.getByRole('list')).not.toHaveClass('home-cards');
  expect(screen.getByRole('listitem')).toHaveClass('w-[clamp(112px,36%,180px)]');
});
