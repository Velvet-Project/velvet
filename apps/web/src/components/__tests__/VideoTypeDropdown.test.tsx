import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import VideoTypeDropdown, { VideoTypeSegments } from '../VideoTypeDropdown';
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

it('keeps Clips scoped to scenes and leaves the saved VR choice intact', () => {
  const onClipsChange = vi.fn();
  render(<VideoTypeDropdown showClips onClipsChange={onClipsChange} />);
  fireEvent.click(screen.getByRole('button', { name: 'Video type: All' }));
  fireEvent.click(screen.getByRole('option', { name: 'Clips' }));
  expect(onClipsChange).toHaveBeenCalledWith(true);
  expect(settingsMock.setVRFilter).not.toHaveBeenCalled();
});

it('offers mutually exclusive video choices and omits Clips for films', () => {
  const onChange = vi.fn();
  const { rerender } = render(
    <VideoTypeSegments isFilm={false} value="clips" onChange={onChange} />
  );
  expect(screen.getByRole('radio', { name: 'Clips' })).toBeChecked();
  expect(screen.getAllByRole('radio', { checked: true })).toHaveLength(1);
  fireEvent.click(screen.getByRole('radio', { name: 'Standard' }));
  expect(onChange).toHaveBeenCalledWith('no-vr');
  rerender(<VideoTypeSegments isFilm value="vr-only" onChange={onChange} />);
  expect(screen.queryByRole('radio', { name: 'Clips' })).toBeNull();
  expect(screen.getByRole('radio', { name: 'VR' })).toBeChecked();
});
