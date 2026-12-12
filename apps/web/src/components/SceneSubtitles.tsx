import React, { useId, useRef, useState } from 'react';
import { useLingui } from '@lingui/react';
import { t } from '@lingui/core/macro';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  attachSceneSubtitle,
  deleteSceneSubtitle,
  listSceneSubtitles,
  subtitleKey,
} from '../platform/velvet/subtitlesApi';

const readText = (file: File): Promise<string> =>
  new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result ?? ''));
    reader.onerror = () => reject(new Error(t`The subtitle file could not be read.`));
    reader.readAsText(file, 'UTF-8');
  });
const inputClass =
  'mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400';
const buttonClass =
  'min-h-[44px] rounded-md border border-noir-600 px-4 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';

export default function SceneSubtitles({
  libraryId,
  sceneId,
  isFilm = false,
}: {
  libraryId: string;
  sceneId: string;
  isFilm?: boolean;
}) {
  useLingui();
  const id = useId();
  const client = useQueryClient();
  const fileInput = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File | null>(null);
  const [label, setLabel] = useState('');
  const [language, setLanguage] = useState('');
  const [notice, setNotice] = useState('');
  const tracks = useQuery({
    queryKey: subtitleKey(libraryId, sceneId),
    queryFn: ({ signal }) => listSceneSubtitles(libraryId, sceneId, signal),
  });
  const refresh = () => client.invalidateQueries({ queryKey: subtitleKey(libraryId, sceneId) });
  const upload = useMutation({
    mutationFn: async () => {
      if (!file || file.size > 2 * 1024 * 1024 || !/\.(srt|vtt)$/i.test(file.name))
        throw new Error(t`Choose an SRT or VTT file up to 2 MiB.`);
      return attachSceneSubtitle(libraryId, sceneId, {
        filename: file.name,
        label: label.trim(),
        language: language.trim(),
        content: await readText(file),
      });
    },
    onSuccess: async () => {
      setFile(null);
      setLabel('');
      setLanguage('');
      if (fileInput.current) fileInput.current.value = '';
      setNotice(t`Subtitles attached. Choose them in the player’s captions menu.`);
      await refresh();
    },
  });
  const detach = useMutation({
    mutationFn: (subtitleId: string) => deleteSceneSubtitle(libraryId, sceneId, subtitleId),
    onSuccess: async () => {
      setNotice(t`Subtitles removed.`);
      await refresh();
    },
  });
  const busy = upload.isPending || detach.isPending;
  const error = upload.error ?? detach.error ?? tracks.error;
  return (
    <section aria-labelledby={`${id}-title`} className="max-w-3xl">
      <h3
        id={`${id}-title`}
        className="text-base font-medium text-pearl-100"
      >{t`Local subtitles`}</h3>
      <p className="mt-2 text-sm text-pearl-400">
        {isFilm
          ? t`Attach UTF-8 SRT or WebVTT files up to 2 MiB. Attachments are saved immediately and available to everyone who can view this film.`
          : t`Attach UTF-8 SRT or WebVTT files up to 2 MiB. Attachments are saved immediately and available to everyone who can view this scene.`}
      </p>
      {tracks.isLoading && (
        <p role="status" className="mt-4 text-sm text-pearl-400">{t`Loading subtitles…`}</p>
      )}
      {tracks.data?.length === 0 && (
        <p className="mt-4 text-sm text-pearl-500">{t`No subtitles attached.`}</p>
      )}
      {!!tracks.data?.length && (
        <ul className="mt-4 divide-y divide-noir-700 rounded-md border border-noir-700">
          {tracks.data.map((track) => (
            <li
              key={track.id}
              className="flex flex-wrap items-center justify-between gap-3 px-3 py-2"
            >
              <div className="min-w-0">
                <a
                  className="break-words text-sm text-crimson-300 underline underline-offset-4 focus-visible:ring-2 focus-visible:ring-crimson-400"
                  href={track.url}
                  target="_blank"
                  rel="noreferrer"
                >
                  {track.label}
                </a>
                <span className="ms-3 text-xs text-pearl-400">{track.language}</span>
              </div>
              <button
                type="button"
                className={buttonClass}
                disabled={busy}
                onClick={() => detach.mutate(track.id)}
                aria-label={t`Remove ${track.label} subtitles`}
              >{t`Remove`}</button>
            </li>
          ))}
        </ul>
      )}
      <form
        className="mt-6 border-t border-noir-700 pt-5"
        onSubmit={(event) => {
          event.preventDefault();
          setNotice('');
          upload.mutate();
        }}
      >
        <label className="block text-sm text-pearl-300">
          {t`Subtitle file`}
          <input
            ref={fileInput}
            type="file"
            accept=".srt,.vtt"
            disabled={busy}
            onChange={(event) => {
              const next = event.target.files?.[0] ?? null;
              setFile(next);
              setLabel(next?.name.replace(/\.(srt|vtt)$/i, '') ?? '');
              upload.reset();
            }}
            className="mt-2 block min-h-[44px] max-w-full text-sm file:me-3 file:rounded-md file:border file:border-noir-600 file:bg-noir-800 file:px-3 file:py-2 file:text-pearl-100"
          />
        </label>
        <div className="mt-4 grid gap-4 sm:grid-cols-2">
          <label className="text-sm text-pearl-300">
            {t`Label`}
            <input
              value={label}
              onChange={(event) => setLabel(event.target.value)}
              maxLength={240}
              disabled={busy}
              className={inputClass}
            />
          </label>
          <label className="text-sm text-pearl-300">
            {t`Language code`}
            <input
              aria-label={t`Language code`}
              value={language}
              onChange={(event) => setLanguage(event.target.value)}
              maxLength={63}
              placeholder="en, ja, pt-BR"
              disabled={busy}
              className={inputClass}
            />
            <span className="mt-1 block text-xs text-pearl-500">{t`Optional. Leave blank if unknown.`}</span>
          </label>
        </div>
        <button type="submit" disabled={!file || busy} className={`${buttonClass} mt-4`}>
          {upload.isPending ? t`Attaching…` : t`Attach subtitles`}
        </button>
      </form>
      {notice && (
        <p role="status" className="mt-4 text-sm text-pearl-300">
          {notice}
        </p>
      )}
      {error && (
        <p role="alert" className="mt-4 text-sm text-crimson-300">
          {error.message}
        </p>
      )}
    </section>
  );
}
