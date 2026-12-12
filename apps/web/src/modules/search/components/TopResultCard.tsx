import SearchResultArtwork from './SearchResultArtwork';
import React from 'react';
import { useNavigate } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import { getSearchNavigationIntent, normalizeSearchResult } from '../searchContracts';
import type { SearchSessionTopResult } from '../searchSession';

interface TopResultCardProps {
  item: SearchSessionTopResult;
  isSelected: boolean;
  onMouseEnter: () => void;
  'data-search-index'?: number;
}

const kindLabel = (kind: SearchSessionTopResult['type']): string => {
  switch (kind) {
    case 'scene':
      return t`Scene`;
    case 'performer':
      return t`Performer`;
    case 'studio':
      return t`Studio`;
    default:
      return t`Tag`;
  }
};

const artworkShape: Record<SearchSessionTopResult['type'], string> = {
  scene: 'w-28 h-16 rounded-lg object-cover',
  performer: 'w-16 h-16 rounded-full object-cover',
  studio: 'w-16 h-16 rounded-lg object-contain',
  tag: 'w-16 h-16 rounded-lg object-cover',
};

const TopResultCard: React.FC<TopResultCardProps> = ({
  item,
  isSelected,
  onMouseEnter,
  'data-search-index': dataSearchIndex,
}) => {
  const navigate = useNavigate();

  const handleClick = () => {
    navigate(
      getSearchNavigationIntent(
        normalizeSearchResult({ kind: item.type, id: item.id, name: item.name })
      )
    );
  };

  return (
    <button
      onClick={handleClick}
      onMouseEnter={onMouseEnter}
      data-search-index={dataSearchIndex}
      role="option"
      aria-selected={isSelected}
      className={`w-full p-4 rounded-lg text-start transition-all duration-150 ${
        isSelected ? 'bg-noir-700 ring-1 ring-pearl-600/30' : 'bg-noir-800/60 hover:bg-noir-700/50'
      }`}
    >
      <div className="flex items-center gap-4">
        <SearchResultArtwork
          id={item.id}
          kind={item.type}
          src={item.image_path}
          resolved={item.artworkResolved}
          className={`shrink-0 bg-noir-700 ${artworkShape[item.type]}`}
        />
        <div className="min-w-0">
          <h3 className="text-lg font-semibold text-pearl-100 truncate">
            <bdi>{item.name}</bdi>
          </h3>
          <span className="inline-block mt-1 px-2 py-0.5 text-[11px] font-medium text-pearl-400 bg-noir-600/60 rounded-full">
            {item.type === 'scene' && item.contentType === 'film' ? t`Film` : kindLabel(item.type)}
          </span>
        </div>
      </div>
    </button>
  );
};

export default TopResultCard;
