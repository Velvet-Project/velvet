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
  [true, 'small', 'sm:basis-1/4', 'md:grid-cols-4'],
  [true, 'medium', 'sm:basis-1/3', 'md:grid-cols-3'],
  [true, 'large', 'sm:basis-1/2', 'md:grid-cols-2'],
  [false, 'large', 'w-[clamp(112px,36%,180px)]', 'md:grid-cols-2'],
] as const)(
  'scrolls on phones and restores the grid at tablet width (wide=%s, size=%s)',
  (wide, size, width, columns) => {
    render(
      filmRail(
        'Films',
        [{ id: '1', libraryId: 'archive', title: 'Test film', contentType: 'film' }],
        'archive',
        size,
        undefined,
        wide
      )
    );
    expect(screen.getByRole('list')).toHaveClass(
      'flex',
      'overflow-x-auto',
      'md:grid',
      'md:overflow-visible',
      columns
    );
    expect(screen.getByRole('listitem')).toHaveClass(width, 'snap-start', 'shrink-0', 'md:w-auto');
    expect(screen.getByRole('link')).toHaveAttribute('href', '/films?library=archive');
  }
);
