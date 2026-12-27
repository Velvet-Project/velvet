import { ArrowsPointingInIcon } from '@heroicons/react/24/outline';
import { playbackHandoffPosition } from '../../utils/playbackHandoff';
import type { CoreResumeProtection } from '../../modules/playback/coreResumeProtection';
import { accountEpoch } from '../../modules/user-data/accountState';
import { prefetchPlaybackPlayer } from '../../components/playerChunks';
import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import CanonicalPlaybackPlayer from '../../components/CanonicalPlaybackPlayer';
import { useSharedMediaQuery } from '../../hooks/useSharedMediaQuery';
import { useScenePlayback } from '../../modules/playback/useScenePlayback';
import { canonicalSceneQueryOptions } from '../../platform/velvet/canonicalSceneQueries';
import { selectClipPlayback } from '../../platform/velvet/canonicalPlaybackSelection';
import { restoreClipFocus } from '../../hooks/usePlaybackWarmIntent';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';
import { usePersistentMiniPlayer } from '../context/PersistentMiniPlayerProvider';

type ClipItem = Pick<CanonicalSceneListItem, 'id' | 'title' | 'libraryId' | 'cardRendition'>;

interface Props {
  items: ClipItem[];
  initialId?: string;
  nextFailed?: boolean;
  previousFailed?: boolean;
  onClose: () => void;
  hasNext?: boolean;
  hasPrevious?: boolean;
  loadPrevious?: () => Promise<unknown>;
  pending?: boolean;
  loadNext?: () => Promise<unknown>;
}

function Clip({
  item,
  autoPlay,
  onClose,
  titleBar,
}: {
  item: ClipItem;
  autoPlay: boolean;
  onClose: () => void;
  titleBar: HTMLDivElement | null;
}) {
  const { activateSession } = usePersistentMiniPlayer();
  const [video, setVideo] = useState<HTMLVideoElement>();
  const protection = useRef<CoreResumeProtection | undefined>(undefined);
  const detail = useQuery({
    ...canonicalSceneQueryOptions(item.id),
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnMount: 'always',
  });
  const scene = detail.data;
  const selected = selectClipPlayback(scene, item.cardRendition?.id);
  const resume = useScenePlayback({
    // Read resume in parallel with the access check. Never mount on cached detail alone.
    sceneId: item.id,
    libraryId: item.libraryId,
    editionId: selected?.edition.id,
    durationSeconds: selected ? selected.rendition.durationMs / 1000 : undefined,
    surface: 'flat',
  });
  if (detail.isPending || !detail.isFetchedAfterMount)
    return <p role="status">{t`Loading player…`}</p>;
  if (
    detail.isError ||
    !scene ||
    scene.library.id !== item.libraryId ||
    scene.contentType !== 'scene' ||
    scene.id !== item.id ||
    !selected
  )
    return <p role="alert">{t`This clip is unavailable.`}</p>;
  if (!resume.ready) return <p role="status">{t`Loading player…`}</p>;
  // Minimize is explicit. Close, Escape and advancing through the queue must
  // never start another player behind the viewer.
  const dock = () => {
    if (
      !video?.isConnected ||
      video.ended ||
      (resume.resumeAccountEpoch !== undefined && resume.resumeAccountEpoch !== accountEpoch())
    )
      return;
    const { rendition, edition, presentation } = selected;
    activateSession({
      sceneId: scene.id,
      libraryId: scene.library.id,
      contentType: 'scene',
      editionId: edition.id,
      presentationId: presentation.id,
      renditionId: rendition.id,
      title: item.title,
      src: '',
      textTracks: [],
      duration: rendition.durationMs / 1000,
      portraitRatio: rendition.width / rendition.height,
      dockCorner: 'bottom-right',
      suppressOverlayOnScene: true,
      currentTime: playbackHandoffPosition(video) ?? resume.startSeconds ?? 0,
      isPlaying: !video.paused,
      keepSavedResume: resume.keepSavedResume,
      coreResumeProtection: protection.current,
      resumeAccountEpoch: resume.resumeAccountEpoch,
    });
    onClose();
  };
  return (
    <>
      <CanonicalPlaybackPlayer
        onReady={setVideo}
        onPlaybackStateChange={(_, current) => {
          protection.current = current;
        }}
        versionPinned
        prominent
        sceneId={scene.id}
        libraryId={scene.library.id}
        editionId={selected.edition.id}
        presentationId={selected.presentation.id}
        renditionId={selected.rendition.id}
        probeSource={selected}
        title={item.title}
        autoPlay={autoPlay}
        keepSavedResume={resume.keepSavedResume}
        resumeAccountEpoch={resume.resumeAccountEpoch}
        initialPosition={resume.startSeconds}
        chapters={resume.chapters}
      />
      {/* Keep the action with its clip, outside the player's volume and casting controls. */}
      {video &&
        titleBar &&
        createPortal(
          <button
            type="button"
            onClick={dock}
            aria-label={t`Go to mini player`}
            title={t`Go to mini player`}
            className="grid size-11 shrink-0 place-items-center rounded-full hover:bg-white/15 focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-white/70"
          >
            <ArrowsPointingInIcon aria-hidden="true" className="size-5" />
          </button>,
          titleBar
        )}
    </>
  );
}

// Only the active clip owns a session. The next detail request can warm source bytes.
export default function ClipViewer({
  items,
  initialId,
  nextFailed,
  previousFailed,
  onClose,
  hasNext,
  hasPrevious,
  loadPrevious,
  pending,
  loadNext,
}: Props) {
  const closeButton = useRef<HTMLButtonElement>(null);
  const [titleBar, setTitleBar] = useState<HTMLDivElement | null>(null);
  const controls = useRef<HTMLDivElement>(null);
  const dialog = useRef<HTMLDialogElement>(null);
  const touch = useRef<{ x: number; y: number } | null>(null);
  const [id, setId] = useState(initialId ?? items[0].id);
  const index = items.findIndex((item) => item.id === id);
  const current = items[index];
  const next = items[index + 1];
  const [visible, setVisible] = useState(!document.hidden);
  const reduced = useSharedMediaQuery('(prefers-reduced-motion: reduce)');
  const saveData = (navigator as Navigator & { connection?: { saveData?: boolean } }).connection
    ?.saveData;
  const automatic = !reduced && !saveData;
  const { clearSession } = usePersistentMiniPlayer();
  useEffect(() => {
    const element = dialog.current!;
    const opener = document.activeElement;
    prefetchPlaybackPlayer();
    clearSession();
    if (element.showModal) element.showModal();
    else element.open = true;
    closeButton.current?.focus({ preventScroll: true });
    const update = () => setVisible(!document.hidden);
    document.addEventListener('visibilitychange', update);
    return () => {
      document.removeEventListener('visibilitychange', update);
      restoreClipFocus(element, opener);
    };
  }, [clearSession]);
  const [playingId, setPlayingId] = useState<string>();
  useQuery({
    ...canonicalSceneQueryOptions(next?.id ?? ''),
    enabled: !!current && !!next && visible && automatic && playingId === id,
    retry: false,
    staleTime: 30000,
  });
  // Fetch one cursor page while its predecessor's last clip plays.
  const requestedTail = useRef<string | null>(null);
  useEffect(() => {
    if (
      !current ||
      next ||
      pending ||
      !hasNext ||
      nextFailed ||
      !automatic ||
      !visible ||
      requestedTail.current === id
    )
      return;
    requestedTail.current = id;
    void loadNext?.();
  }, [current, next, pending, hasNext, nextFailed, automatic, visible, id, loadNext]);
  const [step, setStep] = useState(0);
  const destination = items[index + step];
  useEffect(() => {
    if (!current) {
      onClose();
      return;
    }
    if ((step > 0 && nextFailed) || (step < 0 && previousFailed)) {
      setStep(0);
      return;
    }
    if (step && destination) {
      setId(destination.id);
      setStep(0);
    }
  }, [current, destination, step, onClose, nextFailed, previousFailed]);
  const move = (delta: number) => {
    const target = items[index + delta];
    if (target) {
      setStep(0);
      setId(target.id);
      return;
    }
    if (!(delta > 0 ? hasNext : hasPrevious)) return;
    setStep(delta);
    if (!pending && (delta < 0 || nextFailed || requestedTail.current !== id))
      void (delta > 0 ? loadNext?.() : loadPrevious?.());
  };
  return (
    <dialog
      ref={dialog}
      aria-label={t`Verticals`}
      onCancel={onClose}
      onEndedCapture={(event) => {
        // A loop up to the end of the video starts over instead.
        if (
          automatic &&
          visible &&
          event.target instanceof HTMLVideoElement &&
          event.target.ended &&
          !event.target.closest('[data-ab-loop]')
        )
          move(1);
      }}
      className="vertical-viewer m-auto bg-noir-950 text-pearl-50 backdrop:bg-black"
      onKeyDown={(event) => {
        if (
          event.target !== dialog.current &&
          !(
            event.target instanceof HTMLButtonElement &&
            event.target.parentElement === controls.current
          )
        )
          return;
        if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
          event.preventDefault();
          closeButton.current?.focus({ preventScroll: true });
          move(event.key === 'ArrowDown' ? 1 : -1);
        }
      }}
      onTouchStart={(event) => {
        const point = event.touches[0];
        touch.current =
          event.touches.length === 1 &&
          !(event.target as Element).closest('button,input,[role=slider],[role=menu]')
            ? { x: point.clientX, y: point.clientY }
            : null;
      }}
      onTouchCancel={() => {
        touch.current = null;
      }}
      onTouchEnd={(event) => {
        const start = touch.current;
        touch.current = null;
        if (!start) return;
        const point = event.changedTouches[0];
        const dy = start.y - point.clientY;
        if (Math.abs(dy) > Math.max(60, Math.abs(start.x - point.clientX) * 1.5))
          move(Math.sign(dy));
      }}
    >
      <div
        className="clip-stage"
        onPlayingCapture={(event) => {
          if (event.target instanceof HTMLVideoElement) setPlayingId(id);
        }}
      >
        {visible && current && (
          <Clip
            key={id}
            item={current}
            autoPlay={automatic}
            onClose={onClose}
            titleBar={titleBar}
          />
        )}
      </div>
      <div ref={setTitleBar} className="flex min-h-11 items-center">
        <h2 className="flex-1 truncate px-3 text-sm font-medium">{current?.title}</h2>
      </div>
      <div ref={controls} className="flex justify-around gap-2">
        <button
          type="button"
          className="min-h-11 px-3 disabled:opacity-50"
          disabled={index <= 0 && (!hasPrevious || pending)}
          onClick={() => move(-1)}
        >
          {previousFailed && index === 0 ? t`Retry previous` : t`Previous`}
        </button>
        <button
          ref={closeButton}
          type="button"
          className="min-h-11 px-3"
          onClick={onClose}
        >{t`Close`}</button>
        <button
          type="button"
          className="min-h-11 px-3 disabled:opacity-50"
          disabled={!next && (!hasNext || pending)}
          onClick={() => move(1)}
        >
          {nextFailed && !next ? t`Retry next` : t`Next`}
        </button>
      </div>
    </dialog>
  );
}
