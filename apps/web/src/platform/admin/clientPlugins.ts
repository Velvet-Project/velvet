// A client plugin is a browser app; Core marks it with distribution 'client-plugin'.
export const isClientPlugin = (manifest: { distribution?: string | null }): boolean =>
  manifest.distribution === 'client-plugin';
