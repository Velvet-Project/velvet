import React from 'react';
import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import ConditionalVideoPlayer from '../ConditionalVideoPlayer';

vi.mock('../NativeVideoPlayer', () => ({
  default: () => <div data-testid="native-player">Native Player</div>,
}));

const vidstackProps = vi.fn();
vi.mock('../VidstackVideoPlayer', () => ({
  default: (props: Record<string, unknown>) => {
    vidstackProps(props);
    return <div data-testid="vidstack-player">Vidstack Player</div>;
  },
}));

describe('ConditionalVideoPlayer', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  it('uses Vidstack by default', () => {
    render(<ConditionalVideoPlayer src="/video.mp4" />);

    expect(screen.getByTestId('vidstack-player')).toBeTruthy();
  });

  it('passes the VR projection and 3D start to Vidstack', () => {
    render(
      <ConditionalVideoPlayer src="/video.mp4" vrProjection="vr180-sbs-left" startInVRView docked />
    );

    expect(vidstackProps).toHaveBeenLastCalledWith(
      expect.objectContaining({ vrProjection: 'vr180-sbs-left', startInVRView: true, docked: true })
    );
  });

  it('falls back to native when explicitly forced', () => {
    render(<ConditionalVideoPlayer src="/video.mp4" forcePlayerType="native" />);

    expect(screen.getByTestId('native-player')).toBeTruthy();
    expect(screen.queryByTestId('vidstack-player')).toBeNull();
  });

  it('uses Vidstack for scene-file endpoints unless native is explicitly forced', () => {
    render(
      <ConditionalVideoPlayer src="/media/scene/1173/file?path=%2Fdata%2Fscenes%2Fscene.mp4" />
    );

    expect(screen.getByTestId('vidstack-player')).toBeTruthy();
    expect(screen.queryByTestId('native-player')).toBeNull();
  });
});
