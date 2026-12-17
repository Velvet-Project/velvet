import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import VideoTypeDropdown from '../VideoTypeDropdown';
import type { VRFilter } from '../../types/filters';

const settingsMock = vi.hoisted(() => ({
  vrFilter: 'all' as VRFilter,
  setVRFilter: vi.fn(),
}));

vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    vrFilter: settingsMock.vrFilter,
    setVRFilter: settingsMock.setVRFilter,
  }),
}));

describe('VideoTypeDropdown', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    settingsMock.vrFilter = 'all';
  });

  it('shows video type choices and writes to the existing VR filter setting', () => {
    render(<VideoTypeDropdown />);

    fireEvent.click(screen.getByRole('button', { name: 'Video type: All' }));

    expect(screen.getByRole('listbox', { name: 'Video type' })).toBeTruthy();
    expect(screen.getByRole('option', { name: 'All' })).toBeTruthy();
    expect(screen.getByRole('option', { name: 'VR' })).toBeTruthy();
    expect(screen.getByRole('option', { name: 'Standard' })).toBeTruthy();

    fireEvent.click(screen.getByRole('option', { name: 'VR' }));

    expect(settingsMock.setVRFilter).toHaveBeenCalledWith('vr-only');
  });
});

it('saves Clips in the shared video type preference and leaves films unfiltered', () => {
  settingsMock.vrFilter = 'all';
  const { rerender } = render(<VideoTypeDropdown />);
  fireEvent.click(screen.getByRole('button', { name: 'Video type: All' }));
  fireEvent.click(screen.getByRole('option', { name: 'Verticals' }));
  expect(settingsMock.setVRFilter).toHaveBeenCalledWith('clips');
  settingsMock.vrFilter = 'clips';
  rerender(<VideoTypeDropdown />);
  expect(screen.getByRole('button', { name: 'Video type: Verticals' })).toHaveClass('ring-1');
  rerender(<VideoTypeDropdown showClips={false} />);
  expect(screen.getByRole('button', { name: 'Video type: All' })).not.toHaveClass('ring-1');
  fireEvent.click(screen.getByRole('button', { name: 'Video type: All' }));
  expect(screen.queryByRole('option', { name: 'Verticals' })).toBeNull();
});
