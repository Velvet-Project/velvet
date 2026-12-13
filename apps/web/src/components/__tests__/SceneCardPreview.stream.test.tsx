import React from 'react';
import { act, cleanup, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

// Streaming from a scrubbed position loads its code on hover; the hover delay covers the fetch.

const streamModule = vi.hoisted(() => ({ loads: 0 }));

vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({ videoPreviewEnabled: true, blurImagesEnabled: false }),
}));
vi.mock('../../app/context/ClientPolicyProvider', () => ({
  useClientPolicy: () => ({ imagesAllowed: true }),
}));
vi.mock('../../platform/velvet/webMotionPolicy', () => ({ useReducedMotion: () => false }));
vi.mock('../../hooks/useSharedMediaQuery', () => ({ useSharedMediaQuery: () => true }));
vi.mock('../SceneStreamPreview', () => {
  streamModule.loads += 1;
  return {
    default: ({ sceneId, positionMs }: { sceneId: string; positionMs: number }) => (
      <div data-testid="stream-preview" data-scene={sceneId} data-position={positionMs} />
    ),
  };
});

const continuation = { sceneId: 'scene-1', timelineUrl: '/timeline.vtt', positionMs: 42_000 };

const hover = () =>
  act(() => {
    screen.getByTestId('card').dispatchEvent(new PointerEvent('pointerover', { bubbles: true }));
  });

const renderCard = async () => {
  const { useSceneCardPreview } = await import('../SceneCardPreview');
  const Card = () => {
    const { interactions, preview } = useSceneCardPreview(null, true, false, continuation);
    return (
      <div data-testid="card" {...interactions}>
        {preview}
      </div>
    );
  };
  render(<Card />);
};

beforeEach(() => {
  vi.resetModules();
  vi.useFakeTimers();
  streamModule.loads = 0;
});

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it('continues from the scrubbed time without a second hover delay', async () => {
  await renderCard();
  expect(streamModule.loads).toBe(0);

  hover();
  await vi.waitFor(() =>
    expect(screen.getByTestId('stream-preview')).toHaveAttribute('data-position', '42000')
  );
});

it('dismisses a pointer preview with Escape while keyboard focus is elsewhere', async () => {
  await renderCard();
  hover();
  await vi.waitFor(() => expect(screen.getByTestId('stream-preview')).toBeTruthy());
  act(() => {
    document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
  });
  expect(screen.getByTestId('card')).toBeEmptyDOMElement();
});

it('hides the preview, as a failed stream does, when its code cannot load', async () => {
  vi.doMock('../SceneStreamPreview', () => {
    throw new Error('chunk failed');
  });
  await renderCard();

  hover();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(500);
  });
  // Let the failed import settle and the fallback report it.
  vi.useRealTimers();
  await act(() => new Promise((resolve) => setTimeout(resolve, 50)));

  expect(screen.getByTestId('card')).toBeEmptyDOMElement();
});

it('avoids fetching automatic previews on a metered connection with Save-Data', async () => {
  vi.stubGlobal('navigator', { connection: { saveData: true } });
  await renderCard();
  hover();
  await act(async () => {
    await vi.advanceTimersByTimeAsync(500);
  });
  expect(streamModule.loads).toBe(0);
  expect(screen.getByTestId('card')).toBeEmptyDOMElement();
});
