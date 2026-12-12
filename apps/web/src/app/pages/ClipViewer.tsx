import { useEffect, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import CanonicalPlaybackPlayer from '../../components/CanonicalPlaybackPlayer';
import { useSharedMediaQuery } from '../../hooks/useSharedMediaQuery';
import { useScenePlayback } from '../../modules/playback/useScenePlayback';
import { canonicalSceneQueryOptions } from '../../platform/velvet/canonicalSceneQueries';
import {
  canonicalPlaybackOptions,
  isFlatPlaybackPresentation,
} from '../../platform/velvet/canonicalPlaybackSelection';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';
import { usePersistentMiniPlayer } from '../context/PersistentMiniPlayerProvider';

interface Props {
  items: CanonicalSceneListItem[];
  onClose: () => void;
  hasNext: boolean;
  hasPrevious: boolean;
  loadPrevious: () => Promise<unknown>;
  pending: boolean;
  loadNext: () => Promise<unknown>;
}

function Clip({ item, autoPlay }: { item: CanonicalSceneListItem; autoPlay: boolean }) {
  const detail = useQuery({
    ...canonicalSceneQueryOptions(item.id),
    retry: false,
    refetchOnMount: 'always',
  });
  const scene = detail.data;
  const selected = canonicalPlaybackOptions(scene).find(
    ({ presentation, rendition }) =>
      (!item.cardRendition || item.cardRendition.id === rendition.id) &&
      isFlatPlaybackPresentation(presentation) &&
      presentation.stereoLayout === 'mono' &&
      rendition.width > 0 &&
      rendition.height > rendition.width &&
      rendition.availability.some((location) => location.available)
  );
  const resume = useScenePlayback({
    sceneId: scene?.id,
    libraryId: item.libraryId,
    editionId: selected?.edition.id,
    durationSeconds: selected ? selected.rendition.durationMs / 1000 : undefined,
    surface: 'flat',
  });
  if (detail.isPending || detail.isFetching) return <p role="status">{t`Loading player…`}</p>;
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
  return (
    <CanonicalPlaybackPlayer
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
  );
}

// A keyed player owns the only playback session. The next item warms metadata only.
export default function ClipViewer({
  items,
  onClose,
  hasNext,
  hasPrevious,
  loadPrevious,
  pending,
  loadNext,
}: Props) {
  const dialog = useRef<HTMLDialogElement>(null);
  const touch = useRef<{ x: number; y: number } | null>(null);
  const [id, setId] = useState(items[0].id);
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
    clearSession();
    if (element.showModal) element.showModal();
    else element.open = true;
    const update = () => setVisible(!document.hidden);
    document.addEventListener('visibilitychange', update);
    return () => {
      document.removeEventListener('visibilitychange', update);
      element.close?.();
    };
  }, [clearSession]);
  useQuery({
    ...canonicalSceneQueryOptions(next?.id ?? ''),
    enabled: !!current && !!next && visible && automatic,
    retry: false,
    staleTime: 30000,
  });
  const [step, setStep] = useState(0);
  const destination = items[index + step];
  useEffect(() => {
    if (!current) {
      onClose();
      return;
    }
    if (step && destination) {
      setId(destination.id);
      setStep(0);
    }
  }, [current, destination, step, onClose]);
  const move = (delta: number) => {
    const target = items[index + delta];
    if (target) {
      setStep(0);
      setId(target.id);
      return;
    }
    if (pending || !(delta > 0 ? hasNext : hasPrevious)) return;
    setStep(delta);
    void (delta > 0 ? loadNext() : loadPrevious());
  };
  return (
    <dialog
      ref={dialog}
      aria-label={t`Clips`}
      onCancel={onClose}
      onEndedCapture={(event) => {
        if (automatic && visible && event.target instanceof HTMLVideoElement && event.target.ended)
          move(1);
      }}
      className="m-auto bg-noir-950 text-pearl-50 backdrop:bg-black"
      onKeyDown={(event) => {
        if (
          event.target !== dialog.current &&
          !(
            event.target instanceof HTMLButtonElement &&
            event.target.parentElement === dialog.current?.lastElementChild
          )
        )
          return;
        if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
          event.preventDefault();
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
      <div className="clip-stage">
        {visible && current && <Clip key={id} item={current} autoPlay={automatic} />}
      </div>
      <h2 className="truncate px-3 text-center">{current?.title}</h2>
      <div className="flex justify-around gap-2">
        <button
          type="button"
          className="min-h-11 px-3 disabled:opacity-50"
          disabled={index <= 0 && (!hasPrevious || pending)}
          onClick={() => move(-1)}
        >{t`Previous`}</button>
        <button type="button" className="min-h-11 px-3" onClick={onClose}>{t`Close`}</button>
        <button
          type="button"
          className="min-h-11 px-3 disabled:opacity-50"
          disabled={!next && (!hasNext || pending)}
          onClick={() => move(1)}
        >{t`Next`}</button>
      </div>
    </dialog>
  );
}
