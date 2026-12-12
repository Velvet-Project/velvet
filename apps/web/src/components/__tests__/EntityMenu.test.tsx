import { fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, expect, it, vi } from 'vitest';
import EntityMenu from '../EntityMenu';

const fixture = vi.hoisted(() => ({
  navigate: vi.fn(),
  roles: ['admin'],
  available: true,
  favorites: {
    isLoading: false,
    isPerformerFavorited: vi.fn(() => false),
    isStudioFavorited: vi.fn(() => true),
    addPerformerFavorite: vi.fn(),
    removeStudioFavorite: vi.fn(),
  },
}));

vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: { roles: fixture.roles } }),
}));
vi.mock('../../app/context/CollectionsProvider', () => ({
  useCollectionsAvailability: () => ({ available: fixture.available, isLoading: false }),
}));
vi.mock('../../hooks/useFavorites', () => ({ useFavorites: () => fixture.favorites }));
vi.mock('@tanstack/react-router', () => ({ useNavigate: () => fixture.navigate }));
vi.mock('../CardActions', () => ({
  CardAction: ({ label, run }: { label: string; run: () => void }) => (
    <button onClick={run}>{label}</button>
  ),
}));

beforeEach(() => {
  vi.clearAllMocks();
  fixture.roles = ['admin'];
  fixture.available = true;
});

const show = (kind: 'performer' | 'studio') =>
  render(
    <EntityMenu
      kind={kind}
      id="card-1"
      name="Test"
      artwork="/image"
      libraryId="library-b"
      close={vi.fn()}
    />
  );

it('saves the visible performer, and edits within its source library', () => {
  show('performer');
  fireEvent.click(screen.getByRole('button', { name: 'Save to collection' }));
  expect(fixture.favorites.addPerformerFavorite).toHaveBeenCalledWith({
    id: 'card-1',
    name: 'Test',
    image_path: '/image',
  });
  fireEvent.click(screen.getByRole('button', { name: 'Edit performer' }));
  expect(fixture.navigate).toHaveBeenCalledWith({
    to: '/performer/$id/edit',
    params: { id: 'card-1' },
    search: { library: 'library-b' },
  });
});

it('reflects the studio favorite state without granting viewer edit access', () => {
  fixture.roles = ['viewer'];
  show('studio');
  expect(screen.queryByRole('button', { name: /Edit/ })).toBeNull();
  fireEvent.click(screen.getByRole('button', { name: 'Remove from collection' }));
  expect(fixture.favorites.removeStudioFavorite).toHaveBeenCalledWith('card-1');
});

it('keeps profile navigation available when personal collections are unavailable', () => {
  fixture.available = false;
  fixture.roles = ['viewer'];
  show('performer');
  expect(screen.getAllByRole('button')).toHaveLength(1);
  fireEvent.click(screen.getByRole('button', { name: 'View Performer' }));
  expect(fixture.navigate).toHaveBeenCalledWith({
    to: '/performer/$id',
    params: { id: 'card-1' },
    search: {},
  });
});
