import React, { Suspense, useEffect, useState } from 'react';
import type { QueryClient } from '@tanstack/react-query';
import { queryClient as appQueryClient } from '../../platform/query/client';
import {
  OPEN_PROBLEM_REPORT_EVENT,
  loadScreenshot,
  type OpenProblemReportDetail,
} from '../../modules/diagnostics/openProblemReport';
import { onProblemReportAccountRetired } from '../../modules/diagnostics/problemReportAccount';
import { PROBLEM_REPORT_QUERY_ROOTS } from '../../platform/query/keys';

const ProblemReportDialog = React.lazy(() => {
  // Fetched in parallel, so the screenshot the sheet takes on open does not wait for it.
  loadScreenshot().catch(() => undefined);
  return import('./ProblemReportDialog');
});

/**
 * Mounts the problem report sheet when something asks for it. It renders nothing
 * until then, and the sheet's code loads only on the first open. The sheet belongs to the account
 * signed in when it opened: when that account ends here (sign-out, another account, a re-session,
 * Core refusing it), the sheet closes and its draft, frozen parts and screenshot go with it, and
 * every problem-report query is canceled and dropped.
 */
const ProblemReportHost: React.FC<{ queryClient?: QueryClient }> = ({
  queryClient = appQueryClient,
}) => {
  const [open, setOpen] = useState<OpenProblemReportDetail | null>(null);

  useEffect(() => {
    const show = (event: Event) => {
      const detail = (event as CustomEvent<OpenProblemReportDetail>).detail;
      if (detail?.account) setOpen(detail);
    };
    window.addEventListener(OPEN_PROBLEM_REPORT_EVENT, show);
    const stop = onProblemReportAccountRetired(() => {
      setOpen(null);
      for (const queryKey of PROBLEM_REPORT_QUERY_ROOTS) {
        void queryClient.cancelQueries({ queryKey });
        queryClient.removeQueries({ queryKey });
      }
    });
    return () => {
      window.removeEventListener(OPEN_PROBLEM_REPORT_EVENT, show);
      stop();
    };
  }, [queryClient]);

  if (!open) return null;
  return (
    <Suspense fallback={null}>
      <ProblemReportDialog
        key={`${open.account.epoch}:${open.account.subject}`}
        origin={open.origin}
        account={open.account}
        onClose={() => setOpen(null)}
      />
    </Suspense>
  );
};

export default ProblemReportHost;
