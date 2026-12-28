import { act, renderHook } from '@testing-library/react';
import type { PointerEvent as ReactPointerEvent } from 'react';
import { afterEach, expect, it, vi } from 'vitest';
import { useMiniPlayerDrag } from '../useMiniPlayerDrag';

const pointer = (type: string, pointerId = 1) => {
  const event = new Event(type, { cancelable: true });
  Object.assign(event, { pointerId, clientX: 100, clientY: 100 });
  return event;
};
afterEach(() => vi.restoreAllMocks());

it.each(['unmount', 'scene change', 'cancel'] as const)(
  'retires an active gesture on %s without docking the retired scene',
  (retirement) => {
    const player = document.createElement('div');
    document.body.append(player);
    const setDockCorner = vi.fn();
    const { result, rerender, unmount } = renderHook(
      ({ sceneId }) =>
        useMiniPlayerDrag({ sceneId, playerRef: { current: player }, setDockCorner }),
      { initialProps: { sceneId: 'a' } }
    );
    act(() =>
      result.current.onPointerDown({
        target: player,
        currentTarget: player,
        pointerId: 1,
        clientX: 0,
        clientY: 0,
      } as unknown as ReactPointerEvent<HTMLElement>)
    );
    act(() => window.dispatchEvent(pointer('pointermove')));
    expect(player.style.transform).not.toBe('');
    if (retirement === 'unmount') unmount();
    else if (retirement === 'scene change') rerender({ sceneId: 'b' });
    else act(() => window.dispatchEvent(pointer('pointercancel')));
    act(() => window.dispatchEvent(pointer('pointerup')));
    expect(setDockCorner).not.toHaveBeenCalled();
    expect(player.style.transform).toBe('');
    unmount();
    player.remove();
  }
);

it('ignores other pointers and docks once for the captured pointer', () => {
  const player = document.createElement('div');
  document.body.append(player);
  const setDockCorner = vi.fn();
  const { result, unmount } = renderHook(() =>
    useMiniPlayerDrag({ sceneId: 'a', playerRef: { current: player }, setDockCorner })
  );
  act(() =>
    result.current.onPointerDown({
      target: player,
      currentTarget: player,
      pointerId: 1,
      clientX: 0,
      clientY: 0,
    } as unknown as ReactPointerEvent<HTMLElement>)
  );
  act(() => window.dispatchEvent(pointer('pointerup', 2)));
  expect(setDockCorner).not.toHaveBeenCalled();
  act(() => window.dispatchEvent(pointer('pointerup', 1)));
  expect(setDockCorner).toHaveBeenCalledTimes(1);
  unmount();
  player.remove();
});
