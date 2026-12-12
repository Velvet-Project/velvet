import React from 'react';
import { t } from '@lingui/core/macro';
import { BookmarkIcon, EyeIcon, PencilSquareIcon } from '@heroicons/react/24/outline';
import { useNavigate } from '@tanstack/react-router';
import { useCollectionsAvailability } from '../app/context/CollectionsProvider';
import { useSessionAuth } from '../app/context/SessionAuthProvider';
import { hasAdminAccess } from '../platform/admin/access';
import { useFavorites } from '../hooks/useFavorites';
import { CardAction } from './CardAction';

export default function EntityMenu({
  kind,
  id,
  name,
  artwork,
  libraryId,
  close,
}: {
  kind: 'performer' | 'studio';
  id: string;
  name: string;
  artwork?: string;
  libraryId?: string;
  close: () => void;
}) {
  const navigate = useNavigate();
  const { user } = useSessionAuth();
  const collections = useCollectionsAvailability();
  const favorites = useFavorites();
  const performer = kind === 'performer';
  const saved = performer ? favorites.isPerformerFavorited(id) : favorites.isStudioFavorited(id);
  const item = { id, name, image_path: artwork };
  const toggle = () => {
    if (performer)
      return saved ? favorites.removePerformerFavorite(id) : favorites.addPerformerFavorite(item);
    return saved ? favorites.removeStudioFavorite(id) : favorites.addStudioFavorite(item);
  };
  return (
    <>
      <CardAction
        icon={EyeIcon}
        label={performer ? t`View Performer` : t`View studio`}
        close={close}
        run={() =>
          navigate({ to: performer ? '/performer/$id' : '/studio/$id', params: { id }, search: {} })
        }
      />
      {collections.available && !collections.isLoading && !favorites.isLoading && (
        <CardAction
          icon={BookmarkIcon}
          label={saved ? t`Remove from collection` : t`Save to collection`}
          close={close}
          run={toggle}
        />
      )}
      {libraryId && hasAdminAccess(user) && (
        <CardAction
          icon={PencilSquareIcon}
          label={performer ? t`Edit performer` : t`Edit studio`}
          close={close}
          run={() =>
            navigate({
              to: performer ? '/performer/$id/edit' : '/studio/$id/edit',
              params: { id },
              search: { library: libraryId },
            })
          }
        />
      )}
    </>
  );
}
