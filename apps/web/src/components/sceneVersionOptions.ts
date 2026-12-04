// Kept apart from SceneVersionMenu so pages can name the Auto entry without loading the menu.

/** The Auto entry's value: the server picks the version. */
export const AUTO_VERSION = -2;

export interface SceneVersionOption {
  label: string;
  value: number;
  /** The Auto entry; its label shows the current quality. */
  auto?: boolean;
}
