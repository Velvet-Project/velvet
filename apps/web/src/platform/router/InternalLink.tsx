import { Link, useRouter } from '@tanstack/react-router';
import type { ReactNode } from 'react';

/** Let the shell preserve playback when a panel links to another app route.
 * Standalone panels without a router retain their ordinary anchor behavior. */
export default function InternalLink(props: {
  href: string;
  children: ReactNode;
  className?: string;
  'aria-label'?: string;
}) {
  const router = useRouter({ warn: false });
  return router ? <Link to={props.href} {...props} /> : <a {...props} />;
}
