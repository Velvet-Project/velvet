import React from 'react';
import { useNavigate } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import { CheckCircleIcon, PencilSquareIcon, PhotoIcon } from '@heroicons/react/24/outline';
import CardActions from './CardActions';

export default function GalleryCardActions({
  title,
  search,
  onOpen,
  onSelect,
}: {
  title: string;
  search: { gallery: string; library: string; performer?: string; source?: string };
  onOpen?: (edit: boolean) => void;
  onSelect?: () => void;
}) {
  const navigate = useNavigate();
  const open = (edit: boolean) =>
    onOpen
      ? onOpen(edit)
      : navigate({
          to: '/galleries',
          search: { ...search, edit: edit ? search.gallery : undefined },
        });
  return (
    <CardActions
      title={title}
      className="absolute end-0 bottom-2"
      actions={[
        { label: t`Open gallery`, icon: PhotoIcon, run: () => open(false) },
        { label: t`Edit gallery`, icon: PencilSquareIcon, run: () => open(true) },
        ...(onSelect ? [{ label: t`Select`, icon: CheckCircleIcon, run: onSelect }] : []),
      ]}
    />
  );
}
