import React from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { MediaPlayer } from '@vidstack/react';
import { DefaultLayoutContext, defaultLayoutIcons } from '@vidstack/react/player/layouts/default';

import AudioTrackMenu from '../AudioTrackMenu';
import { audioLanguageName, audioStreamLabels } from '../audioStreamLabels';

class InertIntersectionObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

beforeEach(() => {
  vi.stubGlobal('IntersectionObserver', InertIntersectionObserver);
  vi.stubGlobal('matchMedia', (media: string) => ({
    matches: false,
    media,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  }));
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const streams = [
  { index: 0, codec: 'aac', language: 'eng', channels: 2, default: true },
  { index: 1, codec: 'ac3', language: 'eng', channels: 6, title: 'Commentary', default: false },
  { index: 2, codec: 'opus', language: 'und', channels: 2, default: false },
];

const renderMenu = (shown = streams, onSelect = vi.fn()) => {
  render(
    <MediaPlayer src="" title="Scene">
      <DefaultLayoutContext.Provider
        value={{ icons: defaultLayoutIcons } as unknown as React.ContextType<typeof DefaultLayoutContext>}
      >
        <AudioTrackMenu streams={shown} activeIndex={0} onSelect={onSelect} />
      </DefaultLayoutContext.Provider>
    </MediaPlayer>
  );
  return onSelect;
};

it('labels streams by language, then title, codec and channels', () => {
  expect(audioStreamLabels(streams, 'en')).toEqual([
    'English · AAC Stereo',
    'English · Commentary · AC-3 5.1',
    'Track 3 · Opus Stereo',
  ]);
  expect(
    audioStreamLabels(
      [
        { index: 0, codec: 'aac', language: 'jpn', channels: 2, default: true },
        { index: 1, codec: 'aac', language: 'jpn', channels: 2, default: false },
        { index: 2, codec: 'ac3', channels: 6, channelLayout: '5.0(side)', default: false },
      ],
      'en'
    )
  ).toEqual([
    'Japanese · AAC Stereo · Track 1',
    'Japanese · AAC Stereo · Track 2',
    'Track 3 · AC-3 5.0',
  ]);
  expect(audioLanguageName('ger', 'en')).toBe('German');
  expect(audioLanguageName('', 'en')).toBe('');
  expect(audioLanguageName('fra', '')).toBe('French');
  expect(audioLanguageName('zz-not-a-tag-zz', 'en')).toBe('ZZ-NOT-A-TAG-ZZ');
});

it('offers the streams and plays the one picked', async () => {
  const onSelect = renderMenu();
  const trigger = await screen.findByRole('button', { name: /Audio track/ });
  expect(trigger.textContent).toContain('English · AAC Stereo');
  await act(async () => {
    fireEvent.pointerUp(trigger);
    fireEvent.click(trigger);
  });
  await waitFor(() => expect(trigger).toHaveAttribute('aria-expanded', 'true'));
  const choice = screen.getByRole('menuitemradio', { name: 'English · Commentary · AC-3 5.1' });
  await act(async () => {
    fireEvent.pointerUp(choice);
    fireEvent.click(choice);
  });
  expect(onSelect).toHaveBeenCalledWith(1);
});

it('is not shown for a single stream', () => {
  renderMenu(streams.slice(0, 1));
  expect(screen.queryByRole('button', { name: /Audio track/ })).toBeNull();
});
