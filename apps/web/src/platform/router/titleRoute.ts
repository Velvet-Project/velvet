export const titleRoute = (type?: string | null) =>
  type === 'film' ? ('/film/$id' as const) : ('/scene/$id' as const);

export const titleEditRoute = (type?: string | null) =>
  type === 'film' ? ('/film/$id/edit' as const) : ('/scene/$id/edit' as const);
