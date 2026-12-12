import {
  BookmarkIcon,
  HandThumbDownIcon,
  ArrowTopRightOnSquareIcon,
} from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { useNavigate } from '@tanstack/react-router';
import { titleRoute } from '../platform/router/titleRoute';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import { CardAction } from './CardAction';
import AdminCardActions from './AdminCardActions';
import PersonalCardActions from './PersonalCardActions';

export default function TitleActions({
  scene,
  close,
  saved,
  toggle,
  dismiss,
  removeResume,
}: {
  scene: CanonicalSceneListItem;
  close: () => void;
  saved: boolean;
  toggle?: (event: React.MouseEvent<HTMLButtonElement>) => Promise<void>;
  removeResume?: () => void;
  dismiss?: () => void;
}) {
  const navigate = useNavigate();
  return (
    <>
      <CardAction
        label={scene.contentType === 'film' ? t`View film` : t`View scene`}
        icon={ArrowTopRightOnSquareIcon}
        close={close}
        run={() => navigate({ to: titleRoute(scene.contentType), params: { id: scene.id } })}
      />
      {toggle && (
        <CardAction
          label={saved ? t`Remove from collection` : t`Save to collection`}
          icon={BookmarkIcon}
          close={close}
          run={toggle}
        />
      )}
      {removeResume && (
        <CardAction label={t`Remove from Continue Watching`} close={close} run={removeResume} />
      )}
      {dismiss && (
        <CardAction
          label={t`Not interested`}
          icon={HandThumbDownIcon}
          close={close}
          run={dismiss}
        />
      )}
      <PersonalCardActions scene={scene} close={close} />
      <div className="border-t border-noir-700 empty:hidden">
        <AdminCardActions scene={scene} close={close} />
      </div>
    </>
  );
}
