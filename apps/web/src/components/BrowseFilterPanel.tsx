import React, { useEffect, useRef } from 'react';
import { createPortal } from 'react-dom';
import { t } from '@lingui/core/macro';
import { useFocusTrap } from '../hooks/useFocusTrap';
import { useSharedMediaQuery } from '../hooks/useSharedMediaQuery';

type EntityFields = {
  kind: 'performer' | 'tag' | 'studio';
  query: string;
  sort: string;
  direction: string;
  parentMode: string;
};
type VideoFields = {
  kind: 'video';
  query: string;
  isAdmin: boolean;
  sourceId?: readonly string[];
  sources: { data?: readonly { name: string; id: string; enabled: boolean }[]; isError: boolean };
  route: { sort: string; dir: string; length: string; period: string };
  isFilm: boolean;
  vertical: boolean;
  orientation?: string;
  releaseYear?: number;
};
const kindDescription = (kind: EntityFields['kind']): string => {
  if (kind === 'performer') return t`Browse performers in your library.`;
  if (kind === 'studio') return t`Browse studios in your library.`;
  return t`Browse tags in your library.`;
};

function DirectoryFilters({ kind, query, sort, direction, parentMode }: EntityFields) {
  const [order, setOrder] = React.useState(sort);
  return (
    <>
      {' '}
      <label className="text-xs font-medium text-pearl-400">
        {t`Search`}
        <input
          type="search"
          name="q"
          defaultValue={query}
          placeholder={kindDescription(kind)}
          className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
        />
      </label>
      <label className="text-xs font-medium text-pearl-400">
        {t`Sort by`}
        <select
          name="sort"
          value={order}
          onChange={(event) => setOrder(event.target.value)}
          className="mt-1 min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
        >
          <option value="name">{t`Name`}</option>
          <option value="created_at">{t`Date added`}</option>
          {kind !== 'tag' && <option value="sceneCount">{t`Scene count`}</option>}
          {kind === 'performer' && <option value="birth_date">{t`Birth date`}</option>}
          {kind !== 'tag' && <option value="random">{t`Random`}</option>}
        </select>
      </label>
      <label className="text-xs font-medium text-pearl-400">
        {t`Direction`}
        <select
          name="dir"
          defaultValue={direction}
          disabled={order === 'random'}
          className="mt-1 min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
        >
          <option value="asc">{order === 'name' ? t`A → Z` : t`Oldest or least first`}</option>
          <option value="desc">{order === 'name' ? t`Z → A` : t`Newest or most first`}</option>
        </select>
      </label>
      {kind === 'studio' && (
        <label className="text-xs font-medium text-pearl-400">
          {t`Company type`}
          <select
            name="parent"
            defaultValue={parentMode}
            className="mt-1 min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
          >
            <option value="all">{t`All studios`}</option>
            <option value="parent">{t`Parent companies only`}</option>
            <option value="subsidiary">{t`Subsidiaries only`}</option>
          </select>
        </label>
      )}
    </>
  );
}
function VideoFilters({
  query,
  isAdmin,
  sourceId,
  sources,
  route,
  isFilm,
  vertical,
  orientation,
  releaseYear,
}: VideoFields) {
  const [order, setOrder] = React.useState(route.sort === 'date' ? 'created_at' : route.sort);
  return (
    <>
      {' '}
      <label className="text-xs font-medium text-pearl-400">
        {t`Search`}
        <input
          type="search"
          name="q"
          defaultValue={query}
          className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
        />
      </label>
      {isAdmin && (
        <label className="text-xs font-medium text-pearl-400">
          {t`Location`}
          <select
            name="sourceId"
            defaultValue={sourceId?.join(',') ?? ''}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
          >
            <option value="">{t`All locations`}</option>
            {sourceId && sourceId.length > 1 && (
              <option value={sourceId.join(',')}>{t`Selected locations`}</option>
            )}
            {sourceId?.length === 1 &&
              !sources.data?.some((source) => source.id === sourceId[0]) && (
                <option value={sourceId[0]}>{t`Selected location`}</option>
              )}
            {sources.data
              ?.filter((source) => source.enabled)
              .map((source) => (
                <option key={source.id} value={source.id}>
                  {source.name}
                </option>
              ))}
          </select>
          {sources.isError && <span role="status">{t`Locations could not be loaded.`}</span>}
        </label>
      )}
      <label className="text-xs font-medium text-pearl-400">
        {t`Sort by`}
        <select
          name="sort"
          value={order}
          onChange={(event) => setOrder(event.target.value)}
          className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
        >
          <option value="created_at">{t`Recently added`}</option>
          <option value="updated_at">{t`Recently updated`}</option>
          <option value="title">{t`Title`}</option>
          <option value="duration">{t`Duration`}</option>
        </select>
      </label>
      <label className="text-xs font-medium text-pearl-400">
        {t`Direction`}
        <select
          name="dir"
          defaultValue={route.dir}
          className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
        >
          <option value="DESC">{order === 'title' ? t`Z → A` : t`Newest first`}</option>
          <option value="ASC">{order === 'title' ? t`A → Z` : t`Oldest first`}</option>
        </select>
      </label>
      {!isFilm && vertical && (
        <label className="flex min-h-11 items-center gap-2 text-sm text-pearl-300">
          <input
            type="checkbox"
            name="orientation"
            value="portrait"
            defaultChecked={orientation === 'portrait'}
          />
          {t`Vertical videos`}
        </label>
      )}
      {isFilm && (
        <label className="text-xs font-medium text-pearl-400">
          {t`Release year`}
          <input
            name="releaseYear"
            type="number"
            min={1000}
            max={9999}
            step={1}
            inputMode="numeric"
            defaultValue={releaseYear ?? ''}
            className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
          />
        </label>
      )}
      <label className="text-xs font-medium text-pearl-400">
        {isFilm ? t`Date added` : t`Time period`}
        <select
          name="period"
          defaultValue={route.period}
          className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
        >
          <option value="all">{t`All time`}</option>
          <option value="today">{t`Today`}</option>
          <option value="week">{t`This week`}</option>
          <option value="month">{t`This month`}</option>
          <option value="year">{t`This year`}</option>
        </select>
      </label>
      <label className="text-xs font-medium text-pearl-400">
        {t`Length`}
        <select
          name="length"
          defaultValue={route.length}
          className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
        >
          <option value="all">{t`Any length`}</option>
          <option value="veryShort">{t`Under 10 minutes`}</option>
          <option value="short">{t`10–20 minutes`}</option>
          <option value="medium">{t`20–40 minutes`}</option>
          <option value="long">{t`40–60 minutes`}</option>
          <option value="veryLong">{t`1–2 hours`}</option>
          <option value="movie">{t`Over 2 hours`}</option>
        </select>
      </label>
    </>
  );
}
type Props = {
  fields: EntityFields | VideoFields;
  children: React.ReactNode;
  trigger: React.RefObject<HTMLButtonElement | null>;
  close: () => void;
  apply: React.FormEventHandler<HTMLFormElement>;
};

export default function BrowseFilterPanel({ fields, children, trigger, close, apply }: Props) {
  const sheet = useSharedMediaQuery('(max-width: 1023px)');
  const { containerRef } = useFocusTrap(sheet, close);
  const form = useRef<HTMLFormElement>(null);
  const dismiss = () => {
    close();
    trigger.current?.focus({ preventScroll: true });
  };
  useEffect(() => {
    if (sheet) return;
    const panel = form.current;
    panel?.querySelector<HTMLElement>('input,select')?.focus({ preventScroll: true });
    function outside(event: Event) {
      const node = event.target;
      if (node instanceof Node && !panel?.contains(node) && !trigger.current?.contains(node))
        close();
    }
    document.addEventListener('pointerdown', outside);
    document.addEventListener('focusin', outside);
    return () => {
      document.removeEventListener('pointerdown', outside);
      document.removeEventListener('focusin', outside);
    };
  }, [sheet, trigger, close]);

  const panel = (
    <form
      ref={form}
      role="dialog"
      aria-modal={sheet || undefined}
      aria-label={t`Filters`}
      onKeyDown={(event) => {
        if (event.key === 'Escape' && !event.defaultPrevented) {
          event.stopPropagation();
          dismiss();
        }
      }}
      onSubmit={(event) => {
        apply(event);
        dismiss();
      }}
      className="flex min-h-0 max-h-[min(92dvh,48rem)] w-full flex-col rounded-xl border border-noir-700 bg-noir-850 shadow-xl lg:absolute lg:end-0 lg:top-full lg:z-50 lg:mt-2 lg:max-h-[min(600px,calc(100dvh-12rem))] lg:w-80"
    >
      <h2 className="px-4 pt-3 text-base font-semibold text-pearl-100">{t`Filters`}</h2>
      <div className="flex min-h-0 flex-col gap-3 overflow-y-auto overscroll-contain p-4 [&>*]:shrink-0">
        {fields.kind === 'video' ? <VideoFilters {...fields} /> : <DirectoryFilters {...fields} />}
        {children}
      </div>
      <div className="flex shrink-0 gap-2 border-t border-noir-700 p-3">
        <button
          type="button"
          className="min-h-[44px] px-3 text-sm"
          onClick={dismiss}
        >{t`Cancel`}</button>
        <button
          type="submit"
          className="min-h-[44px] flex-1 rounded-md bg-crimson-600 px-3 text-sm font-medium text-white hover:bg-crimson-500"
        >
          {t`Apply filters`}
        </button>
      </div>
    </form>
  );
  return sheet
    ? createPortal(
        <div
          ref={containerRef}
          className="fixed inset-0 z-[300] flex items-end justify-center bg-black/60 p-2 pb-[max(.5rem,env(safe-area-inset-bottom))]"
          onClick={(event) => {
            if (event.target === event.currentTarget) dismiss();
          }}
        >
          <div className="flex max-h-full w-full max-w-lg">{panel}</div>
        </div>,
        document.body
      )
    : panel;
}
