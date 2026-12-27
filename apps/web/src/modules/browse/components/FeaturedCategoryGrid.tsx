import React from 'react';
import { Link } from '@tanstack/react-router';
import { useQuery } from '@tanstack/react-query';
import {
  GiftIcon,
  GlobeEuropeAfricaIcon,
  HeartIcon,
  ShoppingBagIcon,
  SparklesIcon,
  SwatchIcon,
} from '@heroicons/react/24/outline';
import { plural, t } from '@lingui/core/macro';

import PolicyImage from '../../../components/PolicyImage';
import { useSettings } from '../../../app/context/SettingsProvider';
import { useScopedClientPolicy } from '../../../app/context/ClientPolicyProvider';
import { contentCategoryParameter } from '../../../utils/contentCategory';
import { featuredCategoriesQuery } from '../../../platform/velvet/featuredCategoriesSdk';

interface FeaturedCategoryGridProps {
  libraryId: string;
}

const gridClassName = 'grid grid-cols-2 gap-3 md:grid-cols-3 lg:grid-cols-4';

const categoryGlyphs = new Map([
  ['shoe', ShoppingBagIcon],
  ['shoes', ShoppingBagIcon],
  ['heels', ShoppingBagIcon],
  ['high heels', ShoppingBagIcon],
  ['stockings', SwatchIcon],
  ['lingerie', SwatchIcon],
  ['kissing', HeartIcon],
  ['toys', GiftIcon],
  ['european', GlobeEuropeAfricaIcon],
  ['masturbation', SparklesIcon],
  ['orgasm', SparklesIcon],
]);

function CategoryTileFallback({ name, tagId }: { name: string; tagId: string }) {
  const label = name.trim();
  const Glyph = categoryGlyphs.get(label.toLowerCase());
  if (Glyph) {
    return (
      <div className="flex h-full items-center justify-center" aria-hidden="true">
        <Glyph className="h-9 w-9 text-pearl-400" aria-hidden="true" />
      </div>
    );
  }

  let hash = 2166136261;
  for (const character of tagId) hash = Math.imul(hash ^ character.charCodeAt(0), 16777619);
  const hue = (hash >>> 0) % 360;
  const initial = label.match(/\p{L}\p{M}*/u)?.[0] ?? Array.from(label)[0];
  return (
    <div
      aria-hidden="true"
      className="flex h-full items-center justify-center"
      style={{
        backgroundImage: `linear-gradient(135deg, hsl(${hue} 32% 24%), hsl(${hue} 30% 13%))`,
      }}
    >
      <span className="text-4xl font-semibold text-pearl-100">{initial?.toUpperCase()}</span>
    </div>
  );
}

/**
 * The calculated head of the Categories page: large tiles of tag families, each
 * opening Scenes with any of the family's tags. The order is Core's stored calculation; nothing here
 * reorders by viewing history.
 */
const FeaturedCategoryGrid: React.FC<FeaturedCategoryGridProps> = ({ libraryId }) => {
  const { contentCategory, excludedEntities } = useSettings();
  const clientPolicy = useScopedClientPolicy(libraryId);
  const query = useQuery(
    featuredCategoriesQuery(libraryId, contentCategoryParameter(contentCategory))
  );
  // A tile is one stored calculation for everyone; one named by a blocked tag is left out here.
  const blocked = new Set(excludedEntities.tags.map(({ id }) => id));
  const items = (query.data?.items ?? []).filter((item) => !blocked.has(item.tagId));

  if (query.isError) {
    return (
      <section aria-labelledby="featured-categories-heading" className="mt-6">
        <h2 id="featured-categories-heading" className="text-lg font-semibold text-pearl-50">
          {t`Featured`}
        </h2>
        <p role="alert" className="mt-2 text-sm text-pearl-400">
          {t`Featured categories could not be loaded.`}{' '}
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="min-h-11 text-crimson-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >
            {t`Try again`}
          </button>
        </p>
      </section>
    );
  }
  if (query.data && query.data.computedAt === null && query.data.items.length === 0) {
    // The first calculation runs in the background after setup or an upgrade.
    return (
      <section aria-labelledby="featured-categories-heading" className="mt-6">
        <h2 id="featured-categories-heading" className="text-lg font-semibold text-pearl-50">
          {t`Featured`}
        </h2>
        <p role="status" className="mt-2 text-sm text-pearl-400">
          {t`Featured categories are being prepared.`}
        </p>
      </section>
    );
  }
  if (!query.isLoading && items.length === 0) return null;

  return (
    <section aria-labelledby="featured-categories-heading" className="mt-6">
      <h2 id="featured-categories-heading" className="text-lg font-semibold text-pearl-50">
        {t`Featured`}
      </h2>
      {query.isLoading ? (
        <div aria-busy="true" className={`mt-3 ${gridClassName}`}>
          <p role="status" className="sr-only">{t`Loading…`}</p>
          {Array.from({ length: 8 }, (_, slot) => (
            <div
              key={slot}
              aria-hidden="true"
              className="overflow-hidden rounded-lg border border-noir-700/60 motion-allowed:animate-pulse"
            >
              <div className="aspect-video bg-noir-900" />
              <div className="space-y-2 p-3">
                <div className="h-4 w-2/3 rounded bg-noir-800" />
                <div className="h-3 w-1/3 rounded bg-noir-800" />
              </div>
            </div>
          ))}
        </div>
      ) : (
        <ul className={`mt-3 ${gridClassName}`}>
          {items.map((item) => (
            <li key={item.tagId} className="min-w-0">
              <Link
                to="/scenes"
                search={
                  item.tagIds.length > 1
                    ? { featuredCategory: item.tagId, library: libraryId }
                    : { tags: item.tagId, library: libraryId }
                }
                aria-label={`${item.name}, ${plural(item.sceneCount, { one: '# scene', other: '# scenes' })}`}
                className="group block overflow-hidden rounded-lg border border-noir-700/60 bg-noir-850 transition-colors duration-150 hover:border-noir-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-pearl-400"
              >
                <div className="relative aspect-video overflow-hidden bg-noir-900">
                  {item.cover ? (
                    <PolicyImage
                      src={item.cover.artworkUrl}
                      allowed={clientPolicy.imagesAllowed}
                      alt=""
                      loading="lazy"
                      className="h-full w-full object-cover"
                    />
                  ) : (
                    <CategoryTileFallback name={item.name} tagId={item.tagId} />
                  )}
                </div>
                <div className="p-3">
                  <p className="truncate text-sm font-medium text-pearl-100 underline-offset-4 group-hover:underline">
                    {item.name}
                  </p>
                  <p className="mt-0.5 text-xs text-pearl-500">
                    {plural(item.sceneCount, { one: '# scene', other: '# scenes' })}
                  </p>
                </div>
              </Link>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
};

export default FeaturedCategoryGrid;
