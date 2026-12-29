/**
 * Whether the server stores clips for this person: user data is available and its plugin serves
 * home-rails.v8. A failed read is not available.
 */
export const clipsAvailable = async (): Promise<boolean> => {
  const { readUserDataCapability, readUserDataStatus } = await import('./userDataCapability');
  try {
    if ((await readUserDataCapability()) !== true) return false;
    return (await readUserDataStatus())?.clipsAvailable === true;
  } catch {
    return false;
  }
};
