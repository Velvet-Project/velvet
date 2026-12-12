import {
  ArrowPathIcon,
  InformationCircleIcon,
  MagnifyingGlassIcon,
  PencilSquareIcon,
  PhotoIcon,
} from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { useQueryClient } from '@tanstack/react-query';
import { useNavigate } from '@tanstack/react-router';
import { useSessionAuth } from '../app/context/SessionAuthProvider';
import { hasAdminAccess } from '../platform/admin/access';
import { titleEditRoute } from '../platform/router/titleRoute';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import { CardAction } from './CardAction';

export default function AdminCardActions({
  scene,
  close,
}: {
  scene: CanonicalSceneListItem;
  close: () => void;
}) {
  const { user } = useSessionAuth();
  const client = useQueryClient();
  const navigate = useNavigate();
  if (!hasAdminAccess(user) || !scene.libraryId || !scene.id) return null;

  const edit = (hash: 'details' | 'metadata' | 'artwork' | 'info') =>
    navigate({
      to: titleEditRoute(scene.contentType),
      params: { id: scene.id },
      hash,
      hashScrollIntoView: false,
    });

  const refresh = async () => {
    const { queueSceneMetadataRefresh } = await import('../platform/admin/metadataQueries');
    const result = await queueSceneMetadataRefresh(
      client,
      scene.libraryId,
      [scene.id],
      globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random()}`,
      { isFilm: () => scene.contentType === 'film' }
    );
    if (!result.accepted.includes(scene.id)) throw new Error('Metadata refresh incomplete');
  };

  return (
    <>
      <CardAction
        label={t`Refresh metadata`}
        icon={ArrowPathIcon}
        run={refresh}
        success={t`Metadata refresh queued`}
        close={close}
      />
      <CardAction
        label={t`Edit metadata`}
        icon={PencilSquareIcon}
        run={() => edit('details')}
        close={close}
      />
      <CardAction
        label={t`Match item`}
        icon={MagnifyingGlassIcon}
        run={() => edit('metadata')}
        close={close}
      />
      <CardAction
        label={t`Change artwork`}
        icon={PhotoIcon}
        run={() => edit('artwork')}
        close={close}
      />
      <CardAction
        label={t`View file information`}
        icon={InformationCircleIcon}
        run={() => edit('info')}
        close={close}
      />
    </>
  );
}
