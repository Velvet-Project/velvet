import { useQuery } from '@tanstack/react-query';

import { librariesQueryOptions } from '../velvet/librarySelection';

/** Whether the server really has more than one library; false until the list is known. */
export const useMultipleLibraries = (): boolean =>
  (useQuery(librariesQueryOptions()).data?.length ?? 0) > 1;
