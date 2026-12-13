import React, { useEffect, useRef, useState } from 'react';
import { oneEyeCropStyle, type EyeCropStyle, type PreviewEye } from './scenePreviewSelection';

interface Props {
  url: string;
  onFailure: () => void;
  hls?: boolean;
  initialPosition?: number;
  presentation?: { stereoLayout: string; eyeOrder?: string; flatEyeMode?: string };
  /** Shows one eye of a stereo-packed clip, centered and covering the card. */
  eye?: PreviewEye;
}
const ScenePreviewVideo: React.FC<Props> = ({
  url,
  onFailure,
  hls = false,
  initialPosition = 0,
  presentation,
  eye,
}) => {
  const ref = useRef<HTMLVideoElement>(null);
  const [playing, setPlaying] = useState(false);
  const [eyeCrop, setEyeCrop] = useState<EyeCropStyle | undefined>(undefined);
  const eyeLayout = eye?.stereoLayout;
  const eyeIndex = eye?.index;

  useEffect(() => {
    const video = ref.current;
    setEyeCrop(undefined);
    if (!video || !eyeLayout || eyeIndex === undefined) return;
    const place = () => {
      const container = video.parentElement;
      setEyeCrop(
        oneEyeCropStyle(
          { width: video.videoWidth, height: video.videoHeight },
          { width: container?.clientWidth ?? 0, height: container?.clientHeight ?? 0 },
          { stereoLayout: eyeLayout, index: eyeIndex }
        )
      );
    };
    video.addEventListener('loadedmetadata', place);
    if (video.readyState >= 1) place();
    return () => video.removeEventListener('loadedmetadata', place);
  }, [url, eyeLayout, eyeIndex]);

  useEffect(() => {
    const video = ref.current;
    if (!video) return;
    const started = performance.now();
    const firstPlayback = () => {
      try {
        performance.clearMeasures('velvet:preview');
        performance.measure('velvet:preview', { start: started });
      } catch {
        // Older engines may lack User Timing Level 3.
      }
    };
    video.addEventListener('playing', firstPlayback, { once: true });
    let released = false;
    let destroy: (() => void) | undefined;
    let positioned = false;
    video.muted = true;
    const play = () => {
      if (released) return;
      if (hls && !positioned) {
        positioned = true;
        video.currentTime = initialPosition;
      }
      try {
        void Promise.resolve(video.play()).catch(() => {
          if (!released) onFailure();
        });
      } catch {
        onFailure();
      }
    };
    if (hls) {
      video.addEventListener('loadedmetadata', play);
      if (video.canPlayType('application/vnd.apple.mpegurl')) video.src = url;
      else
        void import('hls.js')
          .then(({ default: Hls }) => {
            if (released) return;
            if (!Hls.isSupported()) {
              onFailure();
              return;
            }
            const engine = new Hls({ startPosition: initialPosition });
            destroy = () => engine.destroy();
            engine.on(Hls.Events.ERROR, (_event, data) => {
              if (data.fatal && !released) onFailure();
            });
            engine.loadSource(url);
            engine.attachMedia(video);
          })
          .catch(() => {
            if (!released) onFailure();
          });
    } else play();
    return () => {
      released = true;
      video.removeEventListener('playing', firstPlayback);
      video.removeEventListener('loadedmetadata', play);
      destroy?.();
      video.pause();
      video.removeAttribute('src');
      video.load();
    };
  }, [url, onFailure, hls, initialPosition]);

  const packed = presentation?.flatEyeMode && presentation.flatEyeMode !== 'full_frame';
  const firstEye =
    (presentation?.flatEyeMode === 'left') !== (presentation?.eyeOrder === 'right_first');
  const crop = eye
    ? eyeCrop
    : packed && presentation?.stereoLayout === 'side_by_side'
      ? { width: '200%', left: firstEye ? 0 : '-100%' }
      : packed && presentation?.stereoLayout === 'top_bottom'
        ? { height: '200%', top: firstEye ? 0 : '-100%' }
        : undefined;
  // A one-eye clip stays hidden until the eye is placed, so the doubled frame never shows.
  const visible = playing && (!eye || !!eyeCrop);

  return (
    <video
      ref={ref}
      src={hls ? undefined : url}
      muted
      loop={!hls}
      playsInline
      preload="none"
      aria-hidden="true"
      tabIndex={-1}
      style={crop}
      data-preview-eye={eye ? `${eye.stereoLayout}:${eye.index}` : undefined}
      data-preview-visible={visible || undefined}
      onPlaying={() => setPlaying(true)}
      onPause={() => setPlaying(false)}
      onEnded={() => setPlaying(false)}
      onError={onFailure}
      className={`pointer-events-none absolute inset-0 h-full w-full motion-safe:transition-opacity motion-safe:duration-200 motion-safe:ease-out ${eye ? 'max-w-none object-fill' : 'object-cover'} ${visible ? 'opacity-100' : 'opacity-0'}`}
    />
  );
};

export default ScenePreviewVideo;
