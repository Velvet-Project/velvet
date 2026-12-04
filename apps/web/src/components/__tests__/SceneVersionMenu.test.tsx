import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import SceneVersionMenu from '../SceneVersionMenu';
import { AUTO_VERSION } from '../sceneVersionOptions';

const filesWithAuto = [
  { label: 'Auto', value: AUTO_VERSION, auto: true },
  { label: '1080p H264', value: 0 },
  { label: '2160p HEVC HDR', value: 1 },
];

describe('SceneVersionMenu', () => {
  it('does not render when there is only one file version', () => {
    const { container } = render(
      <SceneVersionMenu
        files={[{ label: '1080p H264', value: 0 }]}
        activeFileIndex={0}
        onSelectVersion={vi.fn()}
      />
    );

    expect(container.textContent).toBe('');
  });

  it('renders a player chrome button and lets people choose another file', () => {
    const onSelectVersion = vi.fn();

    render(
      <SceneVersionMenu
        files={[
          { label: '1080p H264', value: 0 },
          { label: '2160p HEVC HDR', value: 1 },
        ]}
        activeFileIndex={0}
        onSelectVersion={onSelectVersion}
      />
    );

    const trigger = screen.getByRole('button', { name: 'Version: 1080p H264' });
    expect(trigger.textContent).not.toContain('1080p');
    expect(trigger.textContent).toContain('HD');

    fireEvent.click(trigger);

    expect(screen.getByRole('listbox', { name: 'Version' })).toBeTruthy();
    expect(screen.getByRole('option', { name: /^1080p H264 ?Playing$/ })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    fireEvent.click(screen.getByRole('option', { name: '2160p HEVC HDR' }));

    expect(onSelectVersion).toHaveBeenCalledWith(1);
  });

  it('offers Auto with the current quality and returns to it', () => {
    const onSelectVersion = vi.fn();
    const { rerender } = render(
      <SceneVersionMenu
        files={filesWithAuto}
        activeFileIndex={AUTO_VERSION}
        autoQuality="2160p"
        onSelectVersion={onSelectVersion}
      />
    );
    const trigger = screen.getByRole('button', { name: 'Version: Auto · 2160p' });
    expect(trigger.textContent).toContain('4K');
    fireEvent.click(trigger);
    expect(screen.getByRole('option', { name: /^Auto · 2160p ?Playing$/ })).toHaveAttribute(
      'aria-selected',
      'true'
    );
    fireEvent.click(screen.getByRole('option', { name: '1080p H264' }));
    expect(onSelectVersion).toHaveBeenCalledWith(0);

    rerender(
      <SceneVersionMenu
        files={filesWithAuto}
        activeFileIndex={0}
        autoQuality="1080p"
        onSelectVersion={onSelectVersion}
      />
    );
    fireEvent.click(screen.getByRole('button', { name: 'Version: 1080p H264' }));
    fireEvent.click(screen.getByRole('option', { name: 'Auto · 1080p' }));
    expect(onSelectVersion).toHaveBeenLastCalledWith(AUTO_VERSION);
  });

  it('keeps Auto unselected when the pinned version is missing', () => {
    render(
      <SceneVersionMenu files={filesWithAuto} activeFileIndex={-1} onSelectVersion={vi.fn()} />
    );

    fireEvent.click(screen.getByRole('button', { name: 'Version' }));
    expect(screen.getByRole('option', { name: 'Auto' })).toHaveAttribute('aria-selected', 'false');
  });
});
