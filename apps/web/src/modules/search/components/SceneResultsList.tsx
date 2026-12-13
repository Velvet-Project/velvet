import React from 'react';
import SearchSectionHeader from './SearchSectionHeader';
import { t } from '@lingui/core/macro';
import { useNavigate } from '@tanstack/react-router';
import SearchResultArtwork from './SearchResultArtwork';
import { getSearchNavigationIntent, normalizeSearchResult } from '../searchContracts';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';
import { formatShortDate } from '../../../utils/formatting';

import type { SearchSceneSuggestion as SceneResult } from '../searchClient';

interface SceneResultRowProps {
  scene: SceneResult;
  optionIdPrefix?: string;
  globalIndex: number;
  isSelected: boolean;
  onMouseEnter: (globalIndex: number) => void;
  onSelect: () => void;
}

function formatDuration(seconds: number | null | undefined): string {
  if (!seconds) return '';
  const mins = Math.floor(seconds / 60);
  const secs = Math.floor(seconds % 60);
  return `${mins}:${secs.toString().padStart(2, '0')}`;
}

const SceneResultRow: React.FC<SceneResultRowProps> = ({
  scene,
  optionIdPrefix,
  globalIndex,
  isSelected,
  onMouseEnter,
  onSelect,
}) => {
  const navigate = useNavigate();
  const { locale } = useAppLocale();
  const releaseMonth =
    scene.date && Number.isFinite(Date.parse(scene.date))
      ? formatShortDate(scene.date, locale, { month: 'short', year: 'numeric' })
      : '';
  const details = [
    scene.studio_name ?? '',
    releaseMonth,
    scene.duration ? formatDuration(scene.duration) : '',
  ].filter(Boolean);

  return (
    <button
      onClick={() => {
        navigate(getSearchNavigationIntent(normalizeSearchResult(scene)));
        onSelect();
      }}
      onMouseEnter={() => onMouseEnter(globalIndex)}
      id={optionIdPrefix && optionIdPrefix + globalIndex}
      data-search-index={globalIndex}
      role="option"
      aria-selected={isSelected}
      className={`w-full flex items-center gap-3 px-3 py-2.5 min-h-[52px] text-start transition-all duration-150 ${
        isSelected ? 'bg-noir-700' : 'hover:bg-noir-700/50'
      }`}
    >
      {/* Thumbnail */}
      <SearchResultArtwork
        id={scene.id}
        kind="scene"
        src={scene.screenshot}
        resolved={scene.artworkResolved}
        className="shrink-0 w-16 h-9 object-cover rounded bg-noir-700"
      />
      {/* Info */}
      <div className="flex-1 min-w-0">
        <div className="text-sm text-pearl-100 truncate">
          {scene.contentType === 'film' && (
            <span className="me-1 rounded bg-noir-700 px-1 text-xs text-pearl-300">{t`Film`}</span>
          )}
          <bdi>{scene.title}</bdi>
        </div>
        {details.length > 0 && (
          <div className="text-xs text-pearl-500 truncate">
            {scene.studio_name && <bdi>{scene.studio_name}</bdi>}
            {scene.studio_name && details.length > 1 ? ' · ' : ''}
            {details.slice(scene.studio_name ? 1 : 0).join(' · ')}
          </div>
        )}
      </div>
    </button>
  );
};

interface SceneResultsListProps {
  scenes: SceneResult[];
  selectedIndex: number | null;
  optionIdPrefix?: string;
  baseIndex: number;
  onMouseEnter: (globalIndex: number) => void;
  onSelect: () => void;
}

const SceneResultsList: React.FC<SceneResultsListProps> = ({
  scenes,
  selectedIndex,
  optionIdPrefix,
  baseIndex,
  onMouseEnter,
  onSelect,
}) => {
  if (scenes.length === 0) return null;
  const heading = scenes.every((scene) => scene.contentType === 'film')
    ? t`Films`
    : scenes.some((scene) => scene.contentType === 'film')
      ? t`Scenes and films`
      : t`Scenes`;

  return (
    <div>
      <SearchSectionHeader title={heading} compact />
      {scenes.map((scene, i) => (
        <SceneResultRow
          optionIdPrefix={optionIdPrefix}
          key={scene.id}
          scene={scene}
          globalIndex={baseIndex + i}
          isSelected={selectedIndex === baseIndex + i}
          onMouseEnter={onMouseEnter}
          onSelect={onSelect}
        />
      ))}
    </div>
  );
};

export default SceneResultsList;
