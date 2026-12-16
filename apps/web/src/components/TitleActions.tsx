import {
  BookmarkIcon,
  HandThumbDownIcon,
  ArrowTopRightOnSquareIcon,
} from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { useNavigate } from '@tanstack/react-router';
import { titleRoute } from '../platform/router/titleRoute';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import FeedReasonChip from './FeedReasonChip';
import type { RecommendationFeedback } from '../modules/user-data/recommendationFeedback';
import type { FeedReason } from '../utils/recommendations';
import { CardAction } from './CardAction';
import AdminCardActions from './AdminCardActions';
import PersonalCardActions from './PersonalCardActions';

export default function TitleActions({
  scene,
  close,
  saved,
  toggle,
  reason,
  vote,
  onVote,
  removeResume,
}: {
  scene: CanonicalSceneListItem;
  close: () => void;
  saved: boolean;
  toggle?: (event: React.MouseEvent<HTMLButtonElement>) => Promise<void>;
  removeResume?: () => void;
  reason?: FeedReason;
  vote?: RecommendationFeedback['action'];
  onVote?: (action: 'more' | 'dismiss' | 'remove') => void;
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
      <FeedReasonChip
        reason={reason}
        isFilm={scene.contentType === 'film'}
        vote={vote === 'more' || vote === 'dismiss' ? vote : undefined}
        onVote={onVote}
      />
      {onVote && (
        <CardAction
          label={t`Not interested`}
          icon={HandThumbDownIcon}
          close={close}
          run={() => onVote('dismiss')}
        />
      )}
      <PersonalCardActions scene={scene} close={close} />
      <div className="border-t border-noir-700 empty:hidden">
        <AdminCardActions scene={scene} close={close} />
      </div>
    </>
  );
}
