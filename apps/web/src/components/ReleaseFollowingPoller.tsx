import { useEffect } from 'react';
import { useSessionAuth } from '../app/context/SessionAuthProvider';
import { accountSubject } from '../platform/query/accountSubject';
import { lastUserDataHomeFor } from '../modules/user-data/userDataHome';
import { knownSubjectDigest } from '../modules/user-data/accountBuckets';
import { checkBrowserReleaseFollowing } from '../modules/user-data/releaseFollowing';
export default function ReleaseFollowingPoller() {
  const { user } = useSessionAuth();
  const account = accountSubject(user);
  useEffect(() => {
    const check = () => {
      void checkBrowserReleaseFollowing().catch(() => undefined);
    };
    // Bootstrap just resolved storage. Core runs its own checks, so avoid
    // repeating discovery for an empty browser task during first render.
    // The interval and visibility events still recheck for storage changes.
    const digest = account && knownSubjectDigest(account);
    if (!digest || lastUserDataHomeFor(digest, 'release_following') !== 'core') check();
    const interval = window.setInterval(check, 60_000);
    document.addEventListener('visibilitychange', check);
    return () => {
      window.clearInterval(interval);
      document.removeEventListener('visibilitychange', check);
    };
  }, [account]);
  return null;
}
