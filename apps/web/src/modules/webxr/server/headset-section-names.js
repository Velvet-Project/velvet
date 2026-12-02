// The English list names every headset client shows, by section key and group.
export const HEADSET_SECTION_NAMES = Object.freeze({
  recent: 'Recently Added',
  latest: 'Latest Releases',
  flat: '2D',
  favorites: 'Favorites',
  continue: 'Continue Watching',
  history: 'Recently Watched',
  mostplayed: 'Most Played',
  all: 'All Scenes',
});

const GROUP_LABELS = Object.freeze({
  studio: 'Studio',
  performer: 'Performer',
  category: 'Category',
  playlist: 'Playlist',
});

/** A section's list name, with its page number past the first page. */
export function headsetSectionName(section) {
  const base = section.group
    ? `${GROUP_LABELS[section.group]}: ${section.name}`
    : (HEADSET_SECTION_NAMES[section.key] ?? section.name);
  return section.page ? `${base} (page ${section.page})` : base;
}
