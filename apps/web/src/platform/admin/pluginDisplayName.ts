// Installed manifests and saved connections can still carry the old default name.
// Preserve the number Core appends when a library has multiple connections.
export const pluginDisplayName = (id: string | null | undefined, name: string): string =>
  id === 'app.velvetproject.metadata.tmdb'
    ? name.replace(/^TMDB Metadata(?= \d+$|$)/, 'TMDB')
    : name;
