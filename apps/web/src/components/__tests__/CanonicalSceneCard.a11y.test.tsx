import React from 'react';
import { act, render, screen, cleanup, fireEvent, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { FavoritesContext } from '../../app/context/FavoritesContext';
import { useFavorites } from '../../hooks/useFavorites';
import CanonicalSceneCard from '../CanonicalSceneCard';
import { toCanonicalScene } from '../sceneCardScene';
import userEvent from '@testing-library/user-event';
import { LinguiAppProvider, useAppLocale } from '../../i18n/LinguiAppProvider';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';

const { useSceneCardProgress } = vi.hoisted(() => ({ useSceneCardProgress: vi.fn() }));
vi.mock('../AdminCardActions', () => ({ default: () => null }));
vi.mock('../PersonalCardActions', () => ({ default: () => null }));
vi.mock('../../app/context/SceneCardProgressProvider', () => ({ useSceneCardProgress }));

vi.mock('@tanstack/react-router', () => ({
  useNavigate: () => vi.fn(),
  Link: ({
    to,
    ...props
  }: React.AnchorHTMLAttributes<HTMLAnchorElement> & {
    to: string;
    params?: unknown;
    search?: unknown;
  }) => {
    delete props.params;
    delete props.search;
    return <a href={to} {...props} />;
  },
}));
vi.mock('../SceneCardPreview', () => ({
  useSceneCardPreview: () => ({ interactions: {}, preview: null }),
}));
vi.mock('../PolicyImage', () => ({ default: () => null }));
vi.mock('../../hooks/usePlaybackWarmIntent', () => ({
  usePlaybackWarmIntent: () => ({}),
}));

const scene = {
  id: '00000000-0000-4000-8000-000000000001',
  title: 'Scene',
  studios: [],
  performers: [],
  durationMs: 0,
} as unknown as CanonicalSceneListItem;

afterEach(() => {
  cleanup();
  useSceneCardProgress.mockReset();
});

const openActions = () => fireEvent.click(screen.getByRole('button', { name: /More actions for/ }));

describe('CanonicalSceneCard accessibility', () => {
  it('opens collection controls from the caption with the keyboard', async () => {
    render(<CanonicalSceneCard scene={scene} imagesAllowed collectionsEnabled favorited />);
    const trigger = screen.getByRole('button', { name: /More actions for/ });
    expect(trigger.parentElement).toContainElement(screen.getByRole('heading'));
    expect(screen.queryByRole('button', { name: 'Remove from collection' })).toBeNull();
    trigger.focus();
    await userEvent.setup().keyboard('{Enter}');
    expect(await screen.findByRole('button', { name: 'Remove from collection' })).toBeVisible();
  });

  it('labels vertical scenes and suppresses redundant film badges in the film library', () => {
    const view = render(
      <CanonicalSceneCard
        scene={{ ...scene, width: 720, height: 1280, isVr: false }}
        imagesAllowed
      />
    );
    expect(screen.getByRole('link', { name: 'Open Scene' })).toHaveAccessibleDescription(
      'Vertical video'
    );
    view.rerender(
      <CanonicalSceneCard scene={{ ...scene, contentType: 'film' }} imagesAllowed filmLibrary />
    );
    expect(screen.queryByText('Film')).toBeNull();
    expect(screen.queryByText('Vertical video')).toBeNull();
  });

  it.each([40.4, 96])('shows the unfinished %s%% resume position as a bar', (positionSeconds) => {
    useSceneCardProgress.mockReturnValue({
      positionSeconds: positionSeconds * 2,
      durationSeconds: 200,
      completed: false,
    });
    render(<CanonicalSceneCard scene={scene} imagesAllowed />);
    const watched = `${Math.round(positionSeconds)}% watched`;
    expect(screen.getByRole('link', { name: 'Open Scene' })).toHaveAccessibleDescription(watched);
    const bar = screen.getByText(watched).previousElementSibling;
    expect(bar).toHaveStyle({ width: `${positionSeconds}%` });
    expect(bar?.parentElement).toHaveClass('inset-x-0');
  });

  it('omits progress for finished scenes', () => {
    useSceneCardProgress.mockReturnValue({
      positionSeconds: 98,
      durationSeconds: 100,
      completed: true,
    });
    render(<CanonicalSceneCard scene={scene} imagesAllowed />);
    expect(screen.getByRole('link', { name: 'Open Scene' })).not.toHaveAccessibleDescription();
    expect(screen.queryByText('98% watched')).toBeNull();
  });

  it('adds no progress description when there is no progress', () => {
    render(<CanonicalSceneCard scene={scene} imagesAllowed />);
    expect(screen.getByRole('link', { name: 'Open Scene' })).not.toHaveAccessibleDescription();
  });
});

it('saves and removes the canonical scene through user data without opening the scene', async () => {
  const addSceneFavorite = vi.fn();
  const removeSceneFavorite = vi.fn();
  const onOpen = vi.fn();
  function Card({ saved }: { saved: boolean }) {
    const defaults = useFavorites();
    return (
      <FavoritesContext.Provider
        value={{
          ...defaults,
          isSceneFavorited: () => saved,
          addSceneFavorite,
          removeSceneFavorite,
        }}
      >
        <CanonicalSceneCard scene={scene} imagesAllowed collectionsEnabled onOpen={onOpen} />
      </FavoritesContext.Provider>
    );
  }
  const view = render(<Card saved={false} />);
  openActions();
  fireEvent.click(await screen.findByRole('button', { name: 'Save to collection' }));
  expect(addSceneFavorite).toHaveBeenCalledWith(
    expect.objectContaining({ id: scene.id, title: scene.title })
  );
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  view.rerender(<Card saved />);
  openActions();
  fireEvent.click(await screen.findByRole('button', { name: 'Remove from collection' }));
  expect(removeSceneFavorite).toHaveBeenCalledWith(scene.id);
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  openActions();
  const remove = await screen.findByRole('button', { name: 'Remove from collection' });
  removeSceneFavorite.mockRejectedValueOnce(new Error('offline'));
  fireEvent.click(remove);
  expect(remove).toBeDisabled();
  expect(await screen.findByRole('alert')).toHaveTextContent('Try again');
  expect(remove).toBeEnabled();
  expect(onOpen).not.toHaveBeenCalled();
});

it('opens a recommendation explanation without opening the scene and restores focus on Escape', async () => {
  const onOpen = vi.fn();
  render(
    <CanonicalSceneCard
      scene={scene}
      imagesAllowed
      onOpen={onOpen}
      feedReason={{ type: 'recommendation', because: 'Earlier scene' }}
    />
  );
  expect(screen.queryByRole('button', { name: 'Why this scene?' })).toBeNull();
  const trigger = screen.getByRole('button', { name: /More actions for/ });
  fireEvent.click(trigger);
  const dialog = await screen.findByRole('dialog');
  const why = await within(dialog).findByRole('button', { name: 'Why this scene?' });
  fireEvent.click(why);
  expect(await screen.findByText('Because you watched Earlier scene')).toBeVisible();
  expect(trigger).toHaveAttribute('aria-expanded', 'true');
  expect(onOpen).not.toHaveBeenCalled();
  fireEvent.keyDown(why, { key: 'Escape' });
  await waitFor(() => expect(trigger).toHaveAttribute('aria-expanded', 'false'));
  expect(document.activeElement).toBe(trigger);
  expect(onOpen).not.toHaveBeenCalled();
});

it('hides the explanation trigger when the rail offers no reason', async () => {
  const view = render(<CanonicalSceneCard scene={scene} imagesAllowed />);
  openActions();
  expect(await screen.findByRole('button', { name: 'View scene' })).toBeVisible();
  expect(screen.queryByRole('button', { name: 'Why this scene?' })).toBeNull();
  view.rerender(
    <CanonicalSceneCard
      scene={scene}
      imagesAllowed
      feedReason={{ type: 'recommendation', because: '' }}
    />
  );
  expect(screen.queryByRole('button', { name: 'Why this scene?' })).toBeNull();
});

it('keeps the full cast in order and reserves two lines even for a short cast', () => {
  const performers = ['Ada', 'Bea', 'Carmen', 'Dina', 'Ellis'].map((name) => ({ id: name, name }));
  const view = render(<CanonicalSceneCard scene={{ ...scene, performers }} imagesAllowed />);
  const cast = screen.getByText('Ada').closest('p')!;
  expect(cast).toHaveTextContent('Ada, Bea, Carmen, Dina, Ellis');
  expect(cast).toHaveClass('line-clamp-2', 'min-h-8');
  view.rerender(
    <CanonicalSceneCard scene={{ ...scene, performers: performers.slice(0, 1) }} imagesAllowed />
  );
  expect(screen.getByText('Ada').closest('p')).toHaveClass('line-clamp-2', 'min-h-8');
});

it.each([
  [3840, 2160, 'equirectangular_360', '4K', '360°'],
  [3840, 1920, 'equirectangular_180', '4K', '180°'],
  [1920, 1080, 'rectilinear', '1080p', undefined],
  [1280, 720, 'rectilinear', '720p', undefined],
])(
  'shows %s × %s and %s metadata in compact thumbnail badges',
  (width, height, projection, quality, angle) => {
    render(
      <CanonicalSceneCard
        scene={{
          ...scene,
          width,
          height,
          durationMs: 62000,
          isVr: Boolean(angle),
          projections: [projection],
        }}
        imagesAllowed
      />
    );
    const thumb = within(screen.getByRole('link', { name: 'Open Scene' }));
    expect(thumb.getByText('01:02').closest('.card-specs')).toHaveClass('end-2');
    if (angle) {
      expect(thumb.getByText(quality)).toBeVisible();
      expect(thumb.getByText(`VR ${angle}`)).toBeVisible();
      expect(thumb.getByRole('img', { name: `VR ${angle}` }).closest('.absolute')).toHaveClass(
        'end-2'
      );
    } else {
      expect(thumb.queryByText(quality)).toBeNull();
      expect(thumb.queryByRole('img', { name: /^VR/ })).toBeNull();
    }
  }
);

it.each([false, true])(
  'uses the same rendition for a tie with Core summary present=%s',
  (withSummary) => {
    const legacy = {
      id: scene.id,
      title: scene.title,
      isVr: true,
      projections: ['equirectangular_360', 'equirectangular_180'],
      files: [
        { rendition_id: 'bbbb', width: 3840, height: 1920, projection: 'equirectangular_360' },
        { rendition_id: 'aaaa', width: 3840, height: 1920, projection: 'equirectangular_180' },
      ],
    };
    // Core summaries override even a conflicting raw file list in a mixed-version payload.
    const payload = withSummary
      ? {
          ...legacy,
          files: [{ ...legacy.files[0], width: 7680, height: 3840 }],
          width: 3840,
          height: 1920,
          cardRendition: { id: 'aaaa', qualityClass: '4K', projection: 'equirectangular_180' },
        }
      : legacy;

    render(<CanonicalSceneCard scene={toCanonicalScene(payload)} imagesAllowed />);
    expect(screen.getByText('4K')).toBeVisible();
    expect(screen.getByRole('link', { name: 'Open Scene' })).toHaveAccessibleDescription('VR 180°');
  }
);

it('keeps rendition dimensions without showing a non-VR resolution badge', () => {
  const canonical = toCanonicalScene({
    id: scene.id,
    title: scene.title,
    files: [
      { width: 3840, height: 1080 },
      { width: 1920, height: 2160 },
      { width: 2560, height: 1440 },
    ],
  });
  expect(canonical).toMatchObject({ width: 1920, height: 2160 });

  render(<CanonicalSceneCard scene={canonical} imagesAllowed />);
  expect(screen.queryByText('1440p')).toBeNull();
  expect(screen.queryByText('4K')).toBeNull();
});

it('shows the release month after the studio and updates it when the locale changes', async () => {
  function SwitchLocale() {
    const { setLocale } = useAppLocale();
    return (
      <>
        <button onClick={() => void setLocale('fr')}>French</button>
        <button onClick={() => void setLocale('en')}>English</button>
      </>
    );
  }
  render(
    <LinguiAppProvider>
      <SwitchLocale />
      <CanonicalSceneCard
        scene={{
          ...scene,
          studios: [{ id: 'studio', name: 'Sailing Studio' }],
          releaseDate: '2024-03-01',
        }}
        imagesAllowed
      />
    </LinguiAppProvider>
  );
  const studio = screen.getByRole('link', { name: 'Sailing Studio' });
  expect(studio.parentElement).toHaveTextContent('Sailing Studio·Mar 2024');
  expect(screen.getByText('Mar 2024')).toHaveAttribute('datetime', '2024-03-01');
  await act(async () => fireEvent.click(screen.getByRole('button', { name: 'French' })));
  expect(await screen.findByText('mars 2024')).toBeVisible();
  await act(async () => fireEvent.click(screen.getByRole('button', { name: 'English' })));
  expect(await screen.findByText('Mar 2024')).toBeVisible();
});

it('only claims VR exclusivity when every supplied format is VR', () => {
  const vr = { projection: 'equirectangular_180', stereoLayout: 'sbs', eyeOrder: 'left_first' };
  const flat = { projection: 'rectilinear', stereoLayout: 'mono', eyeOrder: 'none' };
  const card = (presentationFormats: (typeof vr)[]) => (
    <CanonicalSceneCard
      scene={{ ...scene, isVr: true, projections: [vr.projection], presentationFormats }}
      imagesAllowed
    />
  );
  const view = render(card([vr]));
  expect(screen.getByRole('img', { name: 'VR only · 180°' })).toBeVisible();
  view.rerender(card([vr, flat]));
  expect(screen.getByRole('img', { name: 'VR 180°' })).toBeVisible();
});
