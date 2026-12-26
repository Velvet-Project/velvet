import { useSceneCardPreview } from '../../../components/SceneCardPreview';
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
  id?: string;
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
  scene: 'w-28 h-16 rounded-lg object-contain',
  performer: 'w-16 h-16 rounded-full object-cover',
  studio: 'w-16 h-16 rounded-lg object-contain',
  tag: 'w-16 h-16 rounded-lg object-cover',
};

const TopResultCard: React.FC<TopResultCardProps> = ({
  item,
  isSelected,
  onMouseEnter,
  id,
  'data-search-index': dataSearchIndex,
}) => {
  const navigate = useNavigate();
  const { interactions, preview } = useSceneCardPreview(
    item.type === 'scene' ? item.previewUrl : undefined
  );

  const handleClick = () => {
    navigate(getSearchNavigationIntent(normalizeSearchResult(item)));
  };

  return (
    <button
      {...interactions}
      onClick={handleClick}
      onMouseEnter={onMouseEnter}
      id={id}
      data-search-index={dataSearchIndex}
      role="option"
      aria-selected={isSelected}
      className={`w-full p-3 text-start media-card ${
        isSelected ? 'ring-2 ring-crimson-400' : 'hover:bg-noir-800'
      }`}
    >
      <div className="flex items-center gap-4">
        <SearchResultArtwork
          id={item.id}
          kind={item.type}
          src={item.image_path}
          preview={preview}
          resolved={item.artworkResolved}
          className={`shrink-0 bg-noir-700 ${artworkShape[item.type]}`}
        />
        <div className="min-w-0">
          <h3 className="truncate media-title">
            <bdi>{item.name}</bdi>
          </h3>
          <span className="mt-1 thumbnail-badge">
            {item.type === 'scene' && item.contentType === 'film' ? t`Film` : kindLabel(item.type)}
          </span>
        </div>
      </div>
    </button>
  );
};

export default TopResultCard;
