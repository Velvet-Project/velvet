import { getFormattingLocale } from '../../i18n/formattingLocale';
import PolicyImage from '../PolicyImage';
// src/components/sfw/EmailReadingPane.tsx
import React, { Suspense, lazy, useState } from 'react';
import {
  ArrowLeftIcon,
  PaperClipIcon,
  StarIcon as StarOutline,
  ArrowUturnLeftIcon,
  EllipsisVerticalIcon,
} from '@heroicons/react/24/outline';
import { StarIcon as StarSolid } from '@heroicons/react/24/solid';
import { useRouter } from '@tanstack/react-router';
import { loadNativeVideoPlayer } from '../playerChunks';
import { useCanonicalSceneArtwork } from '../../hooks/useCanonicalSceneArtwork';

import { t } from '@lingui/core/macro';
import { useAppLocale } from '../../i18n/LinguiAppProvider';

// The attachment plays only after a click, so its player loads on demand.
const NativeVideoPlayer = lazy(loadNativeVideoPlayer);
// Pointer or focus on the attachment fetches the player before the click.
const prefetchPlayer = () => {
  loadNativeVideoPlayer().catch(() => undefined);
};

interface Scene {
  id: string;
  libraryId?: string;
  title: string;
  description?: string;
  createdAt: string;
  studio?: { name: string };
  performers?: { name: string }[];
  tags?: { name: string }[];
  artworkUrl?: string;
  durationSeconds?: number;
}

interface EmailReadingPaneProps {
  scene: Scene;
  isStarred: boolean;
  onToggleStar: () => void;
}

const EmailReadingPane: React.FC<EmailReadingPaneProps> = ({ scene, isStarred, onToggleStar }) => {
  const router = useRouter();
  const { locale } = useAppLocale();
  const [showVideo, setShowVideo] = useState(false);

  const formatDate = (dateStr: string): string => {
    const date = new Date(dateStr);
    return date.toLocaleDateString(getFormattingLocale(locale), {
      weekday: 'short',
      month: 'short',
      day: 'numeric',
      year: 'numeric',
      hour: 'numeric',
      minute: '2-digit',
    });
  };

  const performerNames = scene.performers?.map((p) => p.name).join(', ') || '';
  const screenshotUrl = useCanonicalSceneArtwork(scene.id);
  const studioSlug = (scene.studio?.name || 'noreply').toLowerCase().replace(/\s+/g, '.');

  return (
    <div className="flex flex-col h-full bg-white">
      {/* Header toolbar */}
      <div className="flex items-center gap-2 px-4 py-2 border-b border-gray-200 flex-shrink-0">
        <button
          onClick={() => router.history.back()}
          className="p-2 min-h-[44px] min-w-[44px] flex items-center justify-center text-gray-500 hover:text-gray-700 hover:bg-gray-100 rounded-full transition-colors"
          aria-label={t`Back`}
        >
          <ArrowLeftIcon className="rtl:-scale-x-100 h-5 w-5" />
        </button>
        <div className="flex-1" />
        <button
          className="p-2 text-gray-500 hover:text-gray-700 hover:bg-gray-100 rounded-full transition-colors"
          title={t`Reply`}
        >
          <ArrowUturnLeftIcon className="rtl:-scale-x-100 h-4 w-4" />
        </button>
        <button
          className="p-2 text-gray-500 hover:text-gray-700 hover:bg-gray-100 rounded-full transition-colors"
          title={t`More`}
        >
          <EllipsisVerticalIcon className="h-4 w-4" />
        </button>
      </div>

      {/* Email content */}
      <div className="flex-1 overflow-y-auto">
        <div className="max-w-3xl mx-auto px-6 py-4">
          {/* Subject line */}
          <div className="flex items-start gap-3 mb-4">
            <h1 className="text-xl font-normal text-gray-900 flex-1">
              {scene.title || '(no subject)'}
            </h1>
            <button
              onClick={onToggleStar}
              className="p-1 flex-shrink-0"
              aria-label={isStarred ? 'Unstar' : 'Star'}
            >
              {isStarred ? (
                <StarSolid className="h-5 w-5 text-yellow-400" />
              ) : (
                <StarOutline className="h-5 w-5 text-gray-400 hover:text-yellow-400" />
              )}
            </button>
          </div>

          {/* Sender info */}
          <div className="flex items-start gap-3 mb-6">
            {/* Avatar */}
            <div className="h-10 w-10 bg-blue-500 rounded-full flex items-center justify-center text-white font-medium flex-shrink-0">
              {(scene.studio?.name || 'U')[0].toUpperCase()}
            </div>
            <div className="flex-1 min-w-0">
              <div className="flex items-baseline gap-2 flex-wrap">
                <span className="font-medium text-sm text-gray-900">
                  {scene.studio?.name || 'Unknown Sender'}
                </span>
                <span className="text-xs text-gray-500">
                  &lt;{studioSlug}
                  {t`@mail.com>`}
                </span>
              </div>
              <div className="text-xs text-gray-500 mt-0.5">
                {t`to me`}
                {performerNames && `, cc: ${performerNames}`}
              </div>
              <div className="text-xs text-gray-400 mt-0.5">{formatDate(scene.createdAt)}</div>
            </div>
          </div>

          {/* Body — tags as labels, description as email body */}
          <div className="text-sm text-gray-700 leading-relaxed mb-6">
            {scene.tags && scene.tags.length > 0 && (
              <div className="flex flex-wrap gap-1.5 mb-4">
                {scene.tags.map((tag) => (
                  <span
                    key={tag.name}
                    className="inline-flex items-center px-2 py-0.5 bg-gray-100 text-gray-600 text-xs rounded"
                  >
                    {tag.name}
                  </span>
                ))}
              </div>
            )}
            {scene.description && <p className="whitespace-pre-wrap">{scene.description}</p>}
            {!scene.description && <p className="text-gray-400 italic">{t`No message body.`}</p>}
          </div>

          {/* Attachment section */}
          {scene.id && (
            <div className="border border-gray-200 rounded-lg overflow-hidden mb-6">
              <div className="bg-gray-50 px-4 py-2 flex items-center gap-2 border-b border-gray-200">
                <PaperClipIcon className="h-4 w-4 text-gray-500" />
                <span className="text-sm text-gray-600 font-medium">{t`1 Attachment`}</span>
              </div>
              <div className="p-4">
                {!showVideo ? (
                  <button
                    onClick={() => setShowVideo(true)}
                    onPointerEnter={prefetchPlayer}
                    onFocus={prefetchPlayer}
                    className="relative w-full max-w-lg rounded-lg overflow-hidden border border-gray-200 group"
                  >
                    {screenshotUrl && (
                      <PolicyImage
                        src={screenshotUrl}
                        alt={t`Attachment preview`}
                        className="w-full h-auto"
                      />
                    )}
                    <div className="absolute inset-0 bg-black/30 flex items-center justify-center opacity-0 group-hover:opacity-100 transition-opacity">
                      <div className="bg-white/90 rounded-full p-3">
                        <svg
                          className="h-8 w-8 text-gray-700"
                          fill="currentColor"
                          viewBox="0 0 24 24"
                        >
                          <path d="M8 5v14l11-7z" />
                        </svg>
                      </div>
                    </div>
                    <div className="absolute bottom-2 start-2 bg-white/90 text-gray-700 text-xs px-2 py-1 rounded">
                      {t`attachment_001.mp4`}
                    </div>
                  </button>
                ) : (
                  <div className="w-full max-w-2xl">
                    <div className="aspect-video w-full overflow-hidden rounded-lg">
                      <Suspense
                        fallback={
                          <div className="flex h-full w-full items-center justify-center bg-black">
                            <p role="status" className="text-sm text-gray-300">
                              {t`Loading player…`}
                            </p>
                          </div>
                        }
                      >
                        <NativeVideoPlayer
                          src=""
                          sceneId={scene.id}
                          libraryId={scene.libraryId}
                          autoPlay
                          className="h-full w-full"
                        />
                      </Suspense>
                    </div>
                    <div className="text-xs text-gray-500 mt-1">{t`attachment_001.mp4`}</div>
                  </div>
                )}
              </div>
            </div>
          )}
        </div>
      </div>
    </div>
  );
};

export default EmailReadingPane;
