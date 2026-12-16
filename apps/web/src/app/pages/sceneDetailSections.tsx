import React, { useId, useLayoutEffect, useRef, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { BoltIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';

import { formatChapterTime } from '../../utils/chapters';
import type { SceneSpec, SceneSpecKey } from './sceneSpecs';
import type { PositionGroup, ScenePosition } from './scenePositions';
import { isLongSceneDescription } from './sceneDescription';
import type { SceneCredit } from '../../platform/velvet/generated';

// Viewer sections of the scene page in the studio-site layout: the Starring line,
// the spec grid, feature badges, the clamped description and cast and crew.

const specLabel = (key: SceneSpecKey): string => {
  switch (key) {
    case 'duration':
      return t`Duration`;
    case 'releaseDate':
      return t`Release date`;
    case 'resolution':
      return t`Resolution`;
    case 'fps':
      return t`FPS`;
    case 'degree':
      return t`Degree`;
    case 'format':
      return t`Format`;
  }
};

const positionLabel = (group: PositionGroup): string => {
  switch (group) {
    case 'riding':
      return t`Cowgirl`;
    case 'fromBehind':
      return t`Doggystyle`;
    case 'lying':
      return t`Missionary`;
    case 'standing':
      return t`Standing`;
  }
};

// Posture pictograms in the outline icon style the app uses (24px grid, 1.5 stroke).
const POSITION_PATHS: Record<PositionGroup, string> = {
  riding: 'M10 8v6h6v6M10 10.5l4 1.5M5 14h5',
  fromBehind: 'M7 10h10M8 10v7M17 10l1.5 7M4 20h16',
  lying: 'M8 13h12M3 17h18',
  standing: 'M12 7v7M12 14l-3 6M12 14l3 6M8 11l4-2 4 2',
};
const POSITION_HEADS: Record<PositionGroup, [number, number]> = {
  riding: [10, 5],
  fromBehind: [5, 8.5],
  lying: [5, 12],
  standing: [12, 4],
};

export const PositionIcon: React.FC<{ group: PositionGroup; className?: string }> = ({
  group,
  className,
}) => (
  <svg
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    strokeWidth={1.5}
    strokeLinecap="round"
    strokeLinejoin="round"
    aria-hidden="true"
    data-position-icon={group}
    className={className}
  >
    <circle cx={POSITION_HEADS[group][0]} cy={POSITION_HEADS[group][1]} r={2} />
    <path d={POSITION_PATHS[group]} />
  </svg>
);

// Memoized: the performers list keeps its identity between the scene page's re-renders.
export const StarringLine: React.FC<{
  performers: ReadonlyArray<{ id: string; name: string }>;
  film?: boolean;
}> = React.memo(({ performers, film = false }) => {
  const [expanded, setExpanded] = useState(false);
  const collapsible = film && performers.length > 4;
  const visible = collapsible && !expanded ? performers.slice(0, 4) : performers;
  if (performers.length === 0) return null;
  return (
    <p className="mt-2 text-sm text-pearl-300">
      <span className="text-pearl-500">{t`Starring`}</span>{' '}
      {visible.map((performer, index) => (
        <React.Fragment key={performer.id}>
          {index > 0 && ', '}
          <Link
            to="/performer/$id"
            params={{ id: performer.id }}
            search={{}}
            className="inline-block max-w-full break-words leading-6 text-pearl-100 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            {performer.name}
          </Link>
        </React.Fragment>
      ))}
      {collapsible && (
        <button
          type="button"
          className="ms-2 inline-flex min-h-11 items-center rounded-sm font-medium text-crimson-300 hover:underline focus-visible:ring-2 focus-visible:ring-crimson-400"
          aria-expanded={expanded}
          onClick={() => setExpanded(!expanded)}
        >
          {expanded ? t`Show less cast` : t`View full cast`}
        </button>
      )}
    </p>
  );
});
StarringLine.displayName = 'StarringLine';

/**
 * Compact metadata line with accessible labels. With
 * onChooseVersion, the Resolution value is a button that opens the player's version picker.
 */
// Props equal by value: the scene page rebuilds the specs, positions and jump targets on every
// render with the same content; callbacks are compared by identity.
const samePropsByValue = <P extends object>(previous: P, next: P): boolean => {
  const keys = new Set([...Object.keys(previous), ...Object.keys(next)]) as Set<keyof P>;
  for (const key of keys) {
    const a = previous[key];
    const b = next[key];
    if (a === b) continue;
    if (typeof a === 'function' || typeof b === 'function') return false;
    if (JSON.stringify(a) !== JSON.stringify(b)) return false;
  }
  return true;
};

export const SceneSpecGrid: React.FC<{
  isFilm?: boolean;
  specs: ReadonlyArray<SceneSpec>;
  onChooseVersion?: () => void;
}> = React.memo(({ specs, isFilm, onChooseVersion }) => {
  if (specs.length === 0) return null;
  return (
    <dl
      aria-label={isFilm ? t`Film details` : t`Scene details`}
      className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm tabular-nums text-pearl-300"
      data-testid="scene-spec-grid"
    >
      {specs.map((spec, index) => (
        <div key={spec.key} className="flex min-w-0 items-end gap-2" data-spec={spec.key}>
          <dt className="sr-only">{specLabel(spec.key)}</dt>
          {index > 0 && (
            <span aria-hidden="true" className="text-pearl-500">
              ·
            </span>
          )}
          <dd className="min-w-0 break-words">
            {spec.key === 'resolution' && onChooseVersion ? (
              <button
                type="button"
                onClick={onChooseVersion}
                className="-my-2 inline-block rounded-sm py-2 text-end underline decoration-dotted underline-offset-4 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              >
                {spec.value}
                <span className="sr-only">{t`, choose a version`}</span>
              </button>
            ) : (
              spec.value
            )}
            {spec.key === 'fps' && <span aria-hidden="true"> {t`FPS`}</span>}
          </dd>
        </div>
      ))}
    </dl>
  );
}, samePropsByValue);
SceneSpecGrid.displayName = 'SceneSpecGrid';

/**
 * The interactive-script badge and the position icons. Viewers never see the interactive
 * binding controls, which stay in the admin edit area.
 *
 * A position with a section is a button that jumps the player there: jumpTargets
 * holds the start, in seconds, the next press goes to. Its accessible name is the visible label
 * followed by the destination ("Cowgirl, jump to 13:32"); the destination is screen-reader text
 * after the label, never an aria-label replacing it (WCAG 2.5.3). It keeps the tag-name tooltip,
 * has a 44 px target and a visible focus ring. A position without one is a plain badge, as is
 * every position when the page passes no onJump (no playable rendition: nothing to seek).
 */
export const SceneFeatureBadges: React.FC<{
  interactive: boolean;
  positions: ReadonlyArray<ScenePosition>;
  jumpTargets?: Partial<Record<PositionGroup, number>>;
  onJump?: (group: PositionGroup) => void;
}> = React.memo(({ interactive, positions, jumpTargets = {}, onJump }) => {
  if (!interactive && positions.length === 0) return null;
  // One minimum height per element: a badge's 32 px, or a button's 44 px alone, so the target
  // never depends on which utility the stylesheet emits last.
  const chipClass =
    'inline-flex items-center gap-1.5 rounded-md border border-noir-600 px-2.5 text-xs font-medium text-pearl-200';
  const badgeClass = `${chipClass} min-h-8`;
  return (
    <ul aria-label={t`Features`} className="flex flex-wrap gap-2">
      {interactive && (
        <li className={badgeClass} data-testid="interactive-script-badge">
          <BoltIcon className="h-4 w-4 text-crimson-300" aria-hidden="true" />
          {t`Interactive script`}
        </li>
      )}
      {positions.map((position) => {
        const target = jumpTargets[position.group];
        const content = (
          <>
            <PositionIcon group={position.group} className="h-4 w-4 text-pearl-300" />
            {positionLabel(position.group)}
          </>
        );
        if (target === undefined || !onJump)
          return (
            <li
              key={position.group}
              className={badgeClass}
              title={position.tags.join(', ')}
              data-position-chip={position.group}
            >
              {content}
            </li>
          );
        const time = formatChapterTime(target);
        return (
          <li key={position.group} className="flex">
            <button
              type="button"
              onClick={() => onJump(position.group)}
              title={position.tags.join(', ')}
              data-position-chip={position.group}
              className={`${chipClass} bg-crimson-500/10 border-crimson-400/40 min-h-11 min-w-11 transition-colors hover:border-noir-500 hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400`}
            >
              {content}
              <span className="sr-only">{t`, jump to ${time}`}</span>
              <span aria-hidden="true" className="font-mono text-crimson-300">
                {time}
              </span>
            </button>
          </li>
        );
      })}
    </ul>
  );
}, samePropsByValue);
SceneFeatureBadges.displayName = 'SceneFeatureBadges';

/**
 * The description clamped to four lines with a toggle. The toggle shows when the text is long
 * by the shared rule or when the browser reports it overflowing the clamp at this width.
 *
 * Accessibility: the clamp is visual only (CSS line-clamp), so the whole description stays in
 * the accessibility tree and a screen reader reads all of it whether or not it is expanded. The
 * toggle is for sighted pointer and keyboard users. Its accessible name is its visible text and
 * names what it acts on in both states ("Read full description" / "Show shorter description"),
 * so voice control can say it and it is clear out of context; aria-expanded and aria-controls
 * give its state and target. No aria-label overrides the visible label (WCAG 2.5.3).
 */
export const ClampedDescription: React.FC<{ text: string }> = ({ text }) => {
  const [expanded, setExpanded] = useState(false);
  const [overflowing, setOverflowing] = useState(false);
  const paragraphRef = useRef<HTMLParagraphElement>(null);
  const id = useId();
  useLayoutEffect(() => {
    const paragraph = paragraphRef.current;
    if (!paragraph || expanded) return;
    const measure = () => setOverflowing(paragraph.scrollHeight > paragraph.clientHeight + 1);
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(paragraph);
    return () => observer.disconnect();
  }, [text, expanded]);
  const canToggle = isLongSceneDescription(text) || overflowing;
  return (
    <div className="max-w-[70ch] text-base leading-7 text-pearl-300">
      <p
        id={id}
        ref={paragraphRef}
        data-clamped={!expanded}
        className={`whitespace-pre-wrap break-words ${expanded ? '' : 'line-clamp-4'}`}
      >
        {/* Blank lines between paragraphs would spend the four clamped lines on nothing. */}
        {expanded ? text : text.replace(/\n\s*\n+/g, '\n')}
      </p>
      {canToggle && (
        <button
          type="button"
          aria-expanded={expanded}
          aria-controls={id}
          onClick={() => setExpanded((current) => !current)}
          className="mt-2 min-h-9 text-sm text-crimson-400 transition-colors hover:text-crimson-300 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
        >
          {expanded ? t`Show shorter description` : t`Read full description`}
        </button>
      )}
    </div>
  );
};

type CreditRole = SceneCredit['role'];

const CREDIT_ROLES: CreditRole[] = ['cast', 'director', 'writer', 'producer'];
// Cast shown before "Show full cast".
const CAST_PREVIEW = 12;

const creditRoleLabel = (role: CreditRole): string => {
  switch (role) {
    case 'cast':
      return t`Cast`;
    case 'director':
      return t`Directed by`;
    case 'writer':
      return t`Written by`;
    case 'producer':
      return t`Produced by`;
  }
};

/** Cast and crew; a credit links to a performer only when Core matched its provider ID. */
export const SceneCredits: React.FC<{ credits: ReadonlyArray<SceneCredit> }> = React.memo(
  ({ credits }) => {
    const [showAll, setShowAll] = useState(false);
    const id = useId();
    const groups = CREDIT_ROLES.map((role) => ({
      role,
      credits: credits.filter((credit) => credit.role === role),
    })).filter((group) => group.credits.length > 0);
    if (groups.length === 0) return null;
    return (
      <section className="space-y-3" aria-labelledby={`${id}-heading`}>
        <h3 id={`${id}-heading`} className="text-sm font-medium text-pearl-50">
          {t`Cast and crew`}
        </h3>
        <dl className="grid gap-4 text-sm sm:grid-cols-2">
          {groups.map((group) => {
            const shown =
              group.role === 'cast' && !showAll
                ? group.credits.slice(0, CAST_PREVIEW)
                : group.credits;
            return (
              <div key={group.role} className={group.role === 'cast' ? 'sm:col-span-2' : ''}>
                <dt className="text-xs text-pearl-500">{creditRoleLabel(group.role)}</dt>
                <dd className="mt-1">
                  <ul
                    id={group.role === 'cast' ? `${id}-cast` : undefined}
                    className="flex flex-wrap gap-x-4 gap-y-1 text-pearl-100"
                  >
                    {shown.map((credit, index) => (
                      <li key={`${credit.name}-${credit.character ?? ''}-${index}`}>
                        {credit.performerId ? (
                          <Link
                            to="/performer/$id"
                            params={{ id: credit.performerId }}
                            search={{}}
                            className="underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                          >
                            {credit.name}
                          </Link>
                        ) : (
                          credit.name
                        )}
                        {credit.character ? (
                          <span className="text-pearl-400"> {t`as ${credit.character}`}</span>
                        ) : null}
                      </li>
                    ))}
                  </ul>
                  {group.role === 'cast' && group.credits.length > CAST_PREVIEW ? (
                    <button
                      type="button"
                      aria-expanded={showAll}
                      aria-controls={`${id}-cast`}
                      onClick={() => setShowAll((current) => !current)}
                      className="mt-2 min-h-9 text-sm text-crimson-400 transition-colors hover:text-crimson-300 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                    >
                      {showAll ? t`Show less cast` : t`Show full cast`}
                    </button>
                  ) : null}
                </dd>
              </div>
            );
          })}
        </dl>
      </section>
    );
  }
);
SceneCredits.displayName = 'SceneCredits';
