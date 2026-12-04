import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// The attachment's player is fetched on demand; pointer or focus fetches it before the click.

const nativeModule = vi.hoisted(() => ({ loads: 0 }));

vi.mock('../../NativeVideoPlayer', () => {
  nativeModule.loads += 1;
  return {
    default: ({ sceneId, autoPlay }: { sceneId?: string; autoPlay?: boolean }) => (
      <div data-testid="native-player" data-scene={sceneId} data-autoplay={String(autoPlay)} />
    ),
  };
});
vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useRouter: () => ({ history: { back: vi.fn() } }),
}));
vi.mock('../../../hooks/useCanonicalSceneArtwork', () => ({
  useCanonicalSceneArtwork: () => '',
}));

const scene = { id: 'scene-1', libraryId: 'library-1', title: 'Hello', createdAt: '2026-01-01' };
// A fresh module graph per test: React.lazy keeps a resolved player for the module's lifetime.
const renderPane = async () => {
  const { default: EmailReadingPane } = await import('../EmailReadingPane');
  render(<EmailReadingPane scene={scene} isStarred={false} onToggleStar={() => undefined} />);
};
const attachment = () => screen.getByText('attachment_001.mp4').closest('button')!;

describe('EmailReadingPane attachment', () => {
  beforeEach(() => {
    vi.resetModules();
    nativeModule.loads = 0;
  });

  it('fetches the player only once the attachment is pointed at, then plays it on click', async () => {
    await renderPane();
    expect(nativeModule.loads).toBe(0);

    fireEvent.pointerEnter(attachment());
    await vi.waitFor(() => expect(nativeModule.loads).toBe(1));

    fireEvent.click(attachment());
    const player = await screen.findByTestId('native-player');
    expect(player).toHaveAttribute('data-scene', 'scene-1');
    expect(player).toHaveAttribute('data-autoplay', 'true');
    expect(nativeModule.loads).toBe(1);
  });

  it('plays on a click with no earlier prefetch', async () => {
    await renderPane();
    fireEvent.click(attachment());

    expect(screen.getByRole('status')).toHaveTextContent('Loading player…');
    expect(await screen.findByTestId('native-player')).toHaveAttribute('data-scene', 'scene-1');
  });
});
