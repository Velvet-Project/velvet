export const PROTOCOL_ENTITY_PAGE_SIZE = 50;

const getQueryValue = (query, pascalName, camelName, fallback = undefined) =>
  query?.[pascalName] ?? query?.[camelName] ?? fallback;

const parseLimit = (value, fallback, max) => Math.min(parseInt(value, 10) || fallback, max);

export function scoreProtocolScene(query, scene) {
  if (!query) return 1;
  const score = (value, weight = 1) => {
    const needle = String(query).toLowerCase().trim();
    const haystack = String(value || '')
      .toLowerCase()
      .trim();
    if (haystack === needle) return 10 * weight;
    if (haystack.startsWith(needle)) return 8 * weight;
    if (haystack.includes(needle)) return 7 * weight;
    return 0;
  };
  return Math.max(
    score(scene.title),
    score(scene.details, 0.3),
    score(scene.studio?.name, 0.6),
    ...(scene.performers || []).map((performer) => score(performer.name, 1.5)),
    ...(scene.tags || []).map((tag) => score(tag.name, 0.5))
  );
}

export function normalizeProtocolItemsQuery(query = {}) {
  const filters = getQueryValue(query, 'Filters', 'filters');
  const filtersList = filters
    ? String(filters)
        .split(',')
        .map((filter) => filter.trim().toLowerCase())
    : [];
  const includeItemTypes = getQueryValue(query, 'IncludeItemTypes', 'includeItemTypes');
  return {
    parentId: getQueryValue(query, 'ParentId', 'parentId'),
    startIndex: parseInt(getQueryValue(query, 'StartIndex', 'startIndex', '0'), 10) || 0,
    limit: parseLimit(getQueryValue(query, 'Limit', 'limit', '50'), 100, 100),
    sortBy: String(getQueryValue(query, 'SortBy', 'sortBy', 'DateCreated') || ''),
    sortOrder: String(getQueryValue(query, 'SortOrder', 'sortOrder', 'Descending') || ''),
    includeItemTypes: includeItemTypes
      ? String(includeItemTypes)
          .split(',')
          .map((type) => type.trim())
      : [],
    searchTerm: String(getQueryValue(query, 'SearchTerm', 'searchTerm', '') || ''),
    personIds: String(getQueryValue(query, 'PersonIds', 'personIds', '') || ''),
    studioIds: String(getQueryValue(query, 'StudioIds', 'studioIds', '') || ''),
    genreIds: String(getQueryValue(query, 'GenreIds', 'genreIds', '') || ''),
    genres: String(getQueryValue(query, 'Genres', 'genres', '') || ''),
    tags: String(getQueryValue(query, 'Tags', 'tags', '') || ''),
    hasFavoriteFilter:
      query.IsFavorite === 'true' ||
      query.IsFavorite === true ||
      query.isFavorite === 'true' ||
      query.isFavorite === true ||
      filtersList.includes('isfavorite'),
  };
}

export function mapProtocolSort(input) {
  if (input.parentId === 'recently-released') return { sort: 'date', direction: 'DESC' };
  const sortMap = {
    DateCreated: 'created_at',
    DateLastContentAdded: 'created_at',
    PremiereDate: 'date',
    Date: 'date',
    SortName: 'title',
    Name: 'title',
    Random: 'random',
    PlayCount: 'play_count',
    DatePlayed: 'last_played_at',
    ProductionYear: 'date',
    CommunityRating: 'rating',
    CriticRating: 'rating',
    Runtime: 'duration',
    DateAdded: 'created_at',
  };
  return {
    sort: sortMap[input.sortBy.split(',')[0]] || 'created_at',
    direction: input.sortOrder === 'Ascending' ? 'ASC' : 'DESC',
  };
}
