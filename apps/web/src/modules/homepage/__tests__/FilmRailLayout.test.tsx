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
  [true, 'w-[70%]', 'md:grid-cols-4'],
  [false, 'w-[clamp(112px,36%,180px)]', 'md:grid-cols-2'],
] as const)(
  'scrolls on phones and restores the grid at tablet width (wide=%s)',
  (wide, width, columns) => {
    render(
      filmRail(
        'Films',
        [{ id: '1', libraryId: 'archive', title: 'Test film', contentType: 'film' }],
        'archive',
        'large',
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
