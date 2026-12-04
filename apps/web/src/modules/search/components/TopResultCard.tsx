import SearchResultArtwork from './SearchResultArtwork';
import React from 'react';
import { useNavigate } from '@tanstack/react-router';
import { getSearchNavigationIntent, normalizeSearchResult } from '../searchContracts';

interface TopResultItem {
  id: string;
  name: string;
  image_path?: string;
  artworkResolved?: boolean;
  type: 'performer' | 'studio';
}

interface TopResultCardProps {
  item: TopResultItem;
  isSelected: boolean;
  onMouseEnter: () => void;
  'data-search-index'?: number;
}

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
          className={`shrink-0 w-16 h-16 bg-noir-700 ${item.type === 'performer' ? 'rounded-full object-cover' : 'rounded-lg object-contain'}`}
        />
        <div className="min-w-0">
          <h3 className="text-lg font-semibold text-pearl-100 truncate">
            <bdi>{item.name}</bdi>
          </h3>
          <span className="inline-block mt-1 px-2 py-0.5 text-[11px] font-medium text-pearl-400 bg-noir-600/60 rounded-full capitalize">
            {item.type}
          </span>
        </div>
      </div>
    </button>
  );
};

export default TopResultCard;
