import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// Related scenes are a chunk of their own, which the scene page fetches as it opens. Until it
// arrives the section shows its loading state; code that fails to load shows its error state,
// and Try again fetches it again.

const chunk = {
  loads: 0,
  fail: false,
  gate: Promise.resolve(),
  release: () => undefined as void,
};

const hold = () => {
  chunk.gate = new Promise<void>((resolve) => {
    chunk.release = resolve;
  });
};

// Registered per test (doMock): a module graph evaluates its factory once.
const mockRelatedScenes = () =>
  vi.doMock('../RelatedSceneRecommendations', async () => {
    chunk.loads += 1;
    await chunk.gate;
    if (chunk.fail) throw new Error('chunk failed');
    return {
      default: ({ sceneId }: { sceneId: string }) => <p data-testid="related-scenes">{sceneId}</p>,
    };
  });

const props = { libraryId: 'library-1', sceneId: 'scene-1', imagesAllowed: true };
// A fresh module graph per test: the chunk module keeps what it loaded for its lifetime.
const loadLoader = async () => (await import('../RelatedScenesLoader')).default;
const section = () => screen.getByRole('region', { name: 'Related scenes' });

describe('RelatedScenesLoader', () => {
  beforeEach(() => {
    vi.resetModules();
    mockRelatedScenes();
    Object.assign(chunk, { loads: 0, fail: false, gate: Promise.resolve() });
  });

  afterEach(() => {
    chunk.release();
    vi.restoreAllMocks();
  });

  it('shows the section loading until its code arrives, then the section', async () => {
    hold();
    const RelatedScenesLoader = await loadLoader();
    render(<RelatedScenesLoader {...props} />);
    expect(within(section()).getByRole('status')).toHaveTextContent('Loading…');

    await act(async () => chunk.release());
    expect(await screen.findByTestId('related-scenes')).toHaveTextContent('scene-1');
    expect(screen.queryByRole('status')).toBeNull();
  });

  it('says recommendations could not load when the code fails, and Try again fetches it', async () => {
    chunk.fail = true;
    const RelatedScenesLoader = await loadLoader();
    render(<RelatedScenesLoader {...props} />);
    expect(await within(section()).findByRole('alert')).toHaveTextContent(
      'Recommendations could not be loaded.'
    );

    chunk.fail = false;
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(await screen.findByTestId('related-scenes')).toBeInTheDocument();
    expect(chunk.loads).toBe(2);
  });

  it('leaves nothing behind when it unmounts before the code arrives', async () => {
    hold();
    const errors = vi.spyOn(console, 'error');
    const RelatedScenesLoader = await loadLoader();
    const { unmount } = render(<RelatedScenesLoader {...props} />);
    unmount();

    // A state update reads window.event, which throws once a test's DOM is torn down. React's
    // scheduler reads it too, so count only the reads a state update makes.
    let updates = 0;
    const event = vi.spyOn(window, 'event', 'get').mockImplementation(() => {
      if (new Error().stack?.includes('dispatchSetState')) updates += 1;
      return undefined;
    });
    await act(async () => chunk.release());
    await waitFor(() => expect(chunk.loads).toBe(1));
    await new Promise((resolve) => setTimeout(resolve, 0));
    event.mockRestore();
    expect(updates).toBe(0);
    expect(screen.queryByTestId('related-scenes')).toBeNull();
    expect(errors).not.toHaveBeenCalled();

    // The code that arrived meanwhile renders at once on the next mount.
    render(<RelatedScenesLoader {...props} />);
    expect(screen.getByTestId('related-scenes')).toHaveTextContent('scene-1');
    expect(chunk.loads).toBe(1);
  });

  it('is fetched by the scene page as it opens, before anything renders', async () => {
    hold();
    await import('../../app/pages/CanonicalSceneDetail');
    await waitFor(() => expect(chunk.loads).toBe(1));
  });
});
