import React from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { MediaPlayer, MediaRemoteControl } from '@vidstack/react';

import { DefaultVideoLayout, defaultLayoutIcons } from '@vidstack/react/player/layouts/default';
import MiniPlayerMenuActions from '../MiniPlayerMenuActions';
import PlayerVersionMenu from '../PlayerVersionMenu';
import { AUTO_VERSION } from '../sceneVersionOptions';

// Against the real player: the version menu is one of its menus.

class InertIntersectionObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

const files = [
  { label: 'Auto', value: AUTO_VERSION, auto: true },
  { label: '2160p HEVC', value: 0 },
  { label: '1080p H264', value: 1 },
];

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
  vi.restoreAllMocks();
});

const renderMenu = (onSelectVersion = vi.fn()) => {
  render(
    <MediaPlayer src="" title="Scene">
      <PlayerVersionMenu
        files={files}
        activeFileIndex={AUTO_VERSION}
        autoQuality="2160p"
        onSelectVersion={onSelectVersion}
      />
    </MediaPlayer>
  );
  return onSelectVersion;
};

it('keeps the controls up while open and plays the version picked', async () => {
  const onSelectVersion = renderMenu();
  // The player queues these until media can play, so watch the asks themselves.
  const pause = vi.spyOn(MediaRemoteControl.prototype, 'pauseControls');
  const resume = vi.spyOn(MediaRemoteControl.prototype, 'resumeControls');

  const trigger = await screen.findByRole('button', { name: 'Version: Auto · 2160p' });
  expect(trigger.textContent).toContain('4K');
  await act(async () => {
    fireEvent.pointerUp(trigger);
    fireEvent.click(trigger);
  });
  await waitFor(() => expect(trigger).toHaveAttribute('aria-expanded', 'true'));
  expect(pause).toHaveBeenCalledTimes(1);
  expect(resume).not.toHaveBeenCalled();
  expect(screen.getByRole('menuitemradio', { name: 'Auto · 2160p' })).toHaveAttribute(
    'aria-checked',
    'true'
  );

  const choice = screen.getByRole('menuitemradio', { name: '1080p H264' });
  await act(async () => {
    fireEvent.pointerUp(choice);
    fireEvent.click(choice);
  });
  expect(onSelectVersion).toHaveBeenCalledWith(1);
  await waitFor(() => expect(trigger).toHaveAttribute('aria-expanded', 'false'));
  expect(resume).toHaveBeenCalledTimes(1);
});

it('opens from the keyboard and gives focus back to its button after a pick', async () => {
  const onSelectVersion = renderMenu();
  const trigger = await screen.findByRole('button', { name: /^Version:/ });
  trigger.focus();
  await act(async () => {
    fireEvent.keyDown(trigger, { key: 'Enter' });
    fireEvent.keyUp(trigger, { key: 'Enter' });
  });
  await waitFor(() => expect(trigger).toHaveAttribute('aria-expanded', 'true'));
  // Focus moves into the menu.
  await waitFor(() => expect(document.activeElement?.closest('[role="menu"]')).not.toBeNull());

  const choice = screen.getByRole('menuitemradio', { name: '2160p HEVC' });
  choice.focus();
  await act(async () => {
    fireEvent.keyDown(choice, { key: 'Enter' });
    fireEvent.keyUp(choice, { key: 'Enter' });
  });
  expect(onSelectVersion).toHaveBeenCalledWith(0);
  await waitFor(() => expect(trigger).toHaveAttribute('aria-expanded', 'false'));
  await waitFor(() => expect(document.activeElement).toBe(trigger));
});

it('names the trigger and Auto without the playing quality when none is known', async () => {
  render(
    <MediaPlayer src="" title="Scene">
      <PlayerVersionMenu files={files} activeFileIndex={AUTO_VERSION} onSelectVersion={vi.fn()} />
    </MediaPlayer>
  );
  expect(await screen.findByRole('button', { name: 'Version: Auto' })).toBeInTheDocument();
  expect(document.querySelector('[data-scene-version-trigger]')).not.toBeNull();
});

it('opens dock actions and changes versions inside the real settings menu', async () => {
  const select = vi.fn();
  render(
    <MediaPlayer title="Scene" load="eager" viewType="video" streamType="on-demand">
      <DefaultVideoLayout
        icons={defaultLayoutIcons}
        slots={{
          // The test DOM has no VTTCue implementation.
          captions: null,
          timeSlider: null,
          settingsMenuItemsStart: (
            <>
              <MiniPlayerMenuActions />
              <PlayerVersionMenu
                nested
                files={files}
                activeFileIndex={AUTO_VERSION}
                autoQuality="2160p"
                onSelectVersion={select}
              />
            </>
          ),
        }}
      />
    </MediaPlayer>
  );
  const press = async (button: HTMLElement) =>
    act(async () => {
      fireEvent.pointerUp(button);
      fireEvent.click(button);
    });
  const settings = await screen.findByRole('button', { name: 'Settings' });
  expect(screen.queryByText('Forward 10 seconds')).toBeNull();
  await press(settings);
  expect(await screen.findByRole('menuitem', { name: 'Forward 10 seconds' })).toBeVisible();
  expect(screen.getByText('Back 10 seconds')).toBeVisible();
  await press(screen.getByRole('menuitem', { name: /Version/ }));
  await press(await screen.findByRole('menuitemradio', { name: '1080p H264' }));
  expect(select).toHaveBeenCalledWith(1);
});
