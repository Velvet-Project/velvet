import React, { useEffect, useMemo, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import { useLingui } from '@lingui/react';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import AdminErrorNotice from './AdminErrorNotice';
import LibrarySelect from './LibrarySelect';
import { useSessionAuth } from '../../context/SessionAuthProvider';
import { hasAdminAccess } from '../../../platform/admin/access';
import HomeRedirect from '../../../components/HomeRedirect';
import {
  activatePeopleIdentification,
  invokePeopleTask,
  reviewRelationshipProposal,
  setPeopleIdentificationEnabled,
  updatePeopleIdentificationPolicy,
  type PeoplePolicy,
} from '../../../platform/admin/peopleIdentificationApi';
import {
  actionClass,
  BackgroundWorkPanel,
  ClusterReviewPanel,
  Field,
  ModelLifecyclePanel,
  ProtectedDataLifecyclePanel,
  quietActionClass,
  Section,
} from './PeopleIdentificationPanels';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  peopleClustersQuery,
  peopleEvidenceQuery,
  peopleInstallationQuery,
  peopleJobsQuery,
  peopleOperationMutation,
  peoplePortraitsQuery,
  peopleProposalsQuery,
  peopleReviewsQuery,
  peopleStatusQuery,
} from '../../../platform/admin/peopleIdentificationQueries';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

const emptyPolicy: PeoplePolicy = {
  autoTag: false,
  matchThreshold: 0.88,
  separationThreshold: 0.12,
  expansionThreshold: 0.91,
  unknownClusterThreshold: 0.8,
  modelCalibrations: {},
};

const PeopleIdentificationAdmin: React.FC = () => {
  const { i18n } = useLingui();
  const { user } = useSessionAuth();
  const isAdmin = hasAdminAccess(user);
  const installationQuery = useQuery({ ...peopleInstallationQuery(), enabled: isAdmin });
  const installation = installationQuery.data;
  const locale = getFormattingLocale(i18n.locale);
  const numberFormat = useMemo(() => new Intl.NumberFormat(locale), [locale]);
  const percentFormat = useMemo(
    () => new Intl.NumberFormat(locale, { style: 'percent', maximumFractionDigits: 1 }),
    [locale]
  );
  const scoreFormat = useMemo(
    () => new Intl.NumberFormat(locale, { maximumFractionDigits: 3 }),
    [locale]
  );
  const statusLabel = (status: string): string => {
    switch (status) {
      case 'active':
        return t`Active`;
      case 'queued':
        return t`Queued`;
      case 'running':
        return t`Running`;
      case 'cancelling':
        return t`Canceling`;
      case 'succeeded':
        return t`Succeeded`;
      case 'failed':
        return t`Failed`;
      case 'cancelled':
        return t`Canceled`;
      case 'review_proposed':
        return t`Review proposed`;
      case 'building':
        return t`Building`;
      case 'rollback':
        return t`Rollback available`;
      case 'review_required':
        return t`Review required`;
      case 'auto_apply_requested':
        return t`Automatic tagging requested`;
      case 'named':
        return t`Named`;
      case 'merged':
        return t`Merged`;
      case 'split':
        return t`Split`;
      case 'keep_separate':
        return t`Kept separate`;
      case 'confirmed':
        return t`Confirmed`;
      case 'rejected':
        return t`Rejected`;
      default:
        return t`Unknown status`;
    }
  };
  const reasonLabel = (reason: string): string => {
    switch (reason) {
      case 'portrait_missing_face':
        return t`No face found in portrait`;
      case 'portrait_multiple_faces':
        return t`Multiple faces found in portrait`;
      case 'portrait_quality_gate':
        return t`Portrait quality needs review`;
      default:
        return t`Identity evidence needs review`;
    }
  };
  const isRunnable = installation?.state === 'enabled';
  const statusQuery = useQuery({ ...peopleStatusQuery(), enabled: isAdmin && isRunnable });
  const librariesQuery = useQuery({
    ...librariesQueryOptions(),
    enabled: isAdmin && Boolean(installation),
    retry: false,
  });
  const clustersQuery = useInfiniteQuery({
    ...peopleClustersQuery(),
    enabled: isAdmin && isRunnable,
  });
  const evidenceQuery = useInfiniteQuery({
    ...peopleEvidenceQuery(),
    enabled: isAdmin && isRunnable,
  });
  const reviewsQuery = useInfiniteQuery({
    ...peopleReviewsQuery(),
    enabled: isAdmin && isRunnable,
  });
  const clusters = useMemo(
    () => clustersQuery.data?.pages.flatMap((page) => page.items) ?? [],
    [clustersQuery.data]
  );
  const evidence = useMemo(
    () => evidenceQuery.data?.pages.flatMap((page) => page.items) ?? [],
    [evidenceQuery.data]
  );
  const reviews = useMemo(
    () => reviewsQuery.data?.pages.flatMap((page) => page.items) ?? [],
    [reviewsQuery.data]
  );
  const [libraryId, setLibraryId] = useState('');
  const proposalsQuery = useInfiniteQuery({
    ...peopleProposalsQuery(libraryId),
    enabled: isAdmin && isRunnable && Boolean(libraryId),
  });
  const portraitsQuery = useInfiniteQuery({
    ...peoplePortraitsQuery(libraryId),
    enabled: isAdmin && isRunnable && Boolean(libraryId),
  });
  const proposals = useMemo(
    () => proposalsQuery.data?.pages.flatMap((page) => page.items) ?? [],
    [proposalsQuery.data]
  );
  const portraits = useMemo(
    () => portraitsQuery.data?.pages.flatMap((page) => page.items) ?? [],
    [portraitsQuery.data]
  );
  const jobsQuery = useQuery({
    ...peopleJobsQuery(libraryId),
    enabled: isAdmin && isRunnable && Boolean(libraryId),
  });
  const [policy, setPolicy] = useState<PeoplePolicy>(emptyPolicy);
  const [activationConsent, setActivationConsent] = useState(false);
  const [seed, setSeed] = useState({ performerId: '', imageId: '', evidenceDigest: '' });
  const [operationNotice, setOperationNotice] = useState('');

  useEffect(() => {
    if (statusQuery.data) setPolicy(statusQuery.data.policy);
  }, [statusQuery.data]);

  useEffect(() => {
    if (!libraryId && librariesQuery.data?.[0]) setLibraryId(librariesQuery.data[0].id);
  }, [librariesQuery.data, libraryId]);

  const mutation = useAdminMutation(peopleOperationMutation, {
    onSuccess: () => setOperationNotice(t`Operation completed.`),
  });

  const runTask = (task: string, payload: unknown) =>
    mutation.mutate(() => invokePeopleTask(task, payload));

  const changeThreshold = (field: keyof PeoplePolicy, value: string) => {
    const parsed = Number(value);
    if (Number.isFinite(parsed)) setPolicy((current) => ({ ...current, [field]: parsed }));
  };

  const pageError =
    installationQuery.error ||
    statusQuery.error ||
    librariesQuery.error ||
    clustersQuery.error ||
    evidenceQuery.error ||
    reviewsQuery.error ||
    proposalsQuery.error ||
    portraitsQuery.error ||
    jobsQuery.error ||
    mutation.error;

  if (!isAdmin) {
    return <HomeRedirect />;
  }

  return (
    // A section of Administration (/admin#people-identification), no longer a page under Settings
    // with a back link to it.
    <section id="people-identification" className="admin-section-anchor text-pearl-100">
      <div className="space-y-6 py-8">
        <header>
          <h2 className="text-lg font-semibold text-pearl-50">{t`People Identification`}</h2>
          <p className="mt-1 max-w-2xl text-sm text-pearl-500">
            {t`Review optional biometric matching, clusters, models, and protected data.`}
          </p>
          <p className="mt-2 max-w-3xl text-sm leading-6 text-pearl-400">
            {t`Optional, local face matching for identity seeding, clustering, and multi-person image tags.`}
          </p>
        </header>

        <Link
          to="/admin"
          hash="plugins"
          className="text-sm text-pearl-300 underline"
        >{t`Manage plugin activation and unfinished invocations`}</Link>

        <div className="rounded-lg border border-amber-700/70 bg-amber-950/30 p-4">
          <p className="text-sm font-medium text-amber-200">{t`Sensitive biometric-derived data`}</p>
          <p className="mt-1 text-xs leading-5 text-amber-100/70">
            {t`This experimental plugin is disabled by default. Face embeddings and identity decisions stay inside the selected local backend. Velvet does not upload them to a device cloud. Review retention, backup, and erasure policy before activation.`}
          </p>
        </div>

        {pageError ? (
          <AdminErrorNotice
            summary={t`People identification data could not be loaded. Try again.`}
            detail={pageError instanceof Error ? pageError.message : null}
          />
        ) : null}
        {operationNotice ? (
          <p role="status" className="text-sm text-emerald-300">
            {operationNotice}
          </p>
        ) : null}

        {installationQuery.isPending ? (
          <p role="status" className="text-sm text-pearl-400">
            {t`Checking plugin installation…`}
          </p>
        ) : !installation ? (
          <Section
            title={t`Not installed`}
            description={t`Install the reviewed first-party package from the Velvet plugin catalog when its privacy and signing gates are complete. No biometric database has been created.`}
          >
            <p className="text-sm text-pearl-300">
              {t`The plugin remains unavailable until an administrator deliberately installs and activates it.`}
            </p>
          </Section>
        ) : (
          <>
            <Section
              title={t`Lifecycle`}
              description={t`Installation does not grant permissions or start analysis. Activation is an explicit administrator decision.`}
            >
              <div className="flex flex-wrap items-center justify-between gap-3">
                <div>
                  <p className="text-sm text-pearl-200">
                    {installation.name} · {installation.version}
                  </p>
                  <p className="mt-1 text-xs text-pearl-500">{t`State: ${installation.state}`}</p>
                </div>
                {installation.state === 'awaiting_review' ? (
                  <div className="flex flex-col items-end gap-2">
                    <label className="flex max-w-md items-start gap-2 text-xs text-pearl-400">
                      <input
                        type="checkbox"
                        checked={activationConsent}
                        onChange={(event) => setActivationConsent(event.target.checked)}
                        className="mt-0.5"
                      />
                      <span>{t`I reviewed the biometric privacy, retention, export, and erasure behavior and approve the declared permissions.`}</span>
                    </label>
                    <button
                      className={actionClass}
                      disabled={!activationConsent || mutation.isPending}
                      onClick={() =>
                        mutation.mutate(() => activatePeopleIdentification(installation))
                      }
                    >
                      {t`Activate plugin`}
                    </button>
                  </div>
                ) : (
                  <button
                    className={quietActionClass}
                    disabled={mutation.isPending}
                    onClick={() =>
                      mutation.mutate(() => setPeopleIdentificationEnabled(!isRunnable))
                    }
                  >
                    {isRunnable ? t`Disable analysis` : t`Enable analysis`}
                  </button>
                )}
              </div>
            </Section>

            {isRunnable && statusQuery.data ? (
              <>
                <Section
                  title={t`Backend and activity`}
                  description={t`PostgreSQL + pgvector is recommended. SQLite + sqlite-vec is supported for smaller libraries. MySQL is unsupported.`}
                >
                  <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
                    {[
                      [t`Backend`, statusQuery.data.compatibility.backend],
                      [t`Identity profiles`, statusQuery.data.profileCount],
                      [t`Analyzed images`, statusQuery.data.analysisCount],
                      [t`Unknown clusters`, statusQuery.data.clusterCount],
                      [
                        t`Plugin storage`,
                        t`${statusQuery.data.storageExact ? '' : '≥ '}${numberFormat.format(
                          Math.ceil(statusQuery.data.storageBytes / (1024 * 1024))
                        )} MiB`,
                      ],
                    ].map(([label, value]) => (
                      <div key={String(label)} className="border-s border-noir-600 ps-3">
                        <p className="text-xs text-pearl-500">{label}</p>
                        <p className="mt-1 text-sm text-pearl-100">{value}</p>
                      </div>
                    ))}
                  </div>
                  <p className="text-xs text-pearl-500">
                    {statusQuery.data.compatibility.backend === 'postgres'
                      ? t`PostgreSQL + pgvector`
                      : statusQuery.data.compatibility.backend === 'sqlite'
                        ? t`SQLite + sqlite-vec`
                        : t`Unsupported database backend`}
                  </p>
                </Section>

                <Section
                  title={t`Matching policy`}
                  description={t`Automatic tagging applies evidence-backed high-confidence matches under these thresholds. Ambiguous matches remain review proposals, and manual relationships always win.`}
                >
                  <div className="flex items-center justify-between gap-4">
                    <div>
                      <p className="text-sm text-pearl-200">{t`Automatic tagging`}</p>
                      <p className="mt-1 text-xs text-pearl-500">
                        {t`Keep disabled while validating a new model or library.`}
                      </p>
                    </div>
                    <button
                      role="switch"
                      aria-checked={policy.autoTag}
                      aria-label={t`Automatic tagging`}
                      onClick={() =>
                        setPolicy((current) => ({ ...current, autoTag: !current.autoTag }))
                      }
                      className={`relative inline-flex h-7 w-12 items-center rounded-full transition ${policy.autoTag ? 'bg-crimson-600' : 'bg-noir-600'}`}
                    >
                      <span
                        className={`h-4 w-4 rounded-full bg-white transition-transform ${policy.autoTag ? 'translate-x-6 rtl:-translate-x-6' : 'translate-x-1 rtl:-translate-x-1'}`}
                      />
                    </button>
                  </div>
                  <div className="grid gap-3 sm:grid-cols-2">
                    <Field
                      label={t`Match threshold`}
                      type="number"
                      min={0}
                      max={1}
                      step={0.01}
                      value={policy.matchThreshold}
                      onChange={(value) => changeThreshold('matchThreshold', value)}
                    />
                    <Field
                      label={t`Separation threshold`}
                      type="number"
                      min={0}
                      max={1}
                      step={0.01}
                      value={policy.separationThreshold}
                      onChange={(value) => changeThreshold('separationThreshold', value)}
                    />
                    <Field
                      label={t`Profile expansion threshold`}
                      type="number"
                      min={0}
                      max={1}
                      step={0.01}
                      value={policy.expansionThreshold}
                      onChange={(value) => changeThreshold('expansionThreshold', value)}
                    />
                    <Field
                      label={t`Unknown cluster threshold`}
                      type="number"
                      min={0}
                      max={1}
                      step={0.01}
                      value={policy.unknownClusterThreshold}
                      onChange={(value) => changeThreshold('unknownClusterThreshold', value)}
                    />
                  </div>
                  <button
                    className={actionClass}
                    disabled={mutation.isPending}
                    onClick={() => mutation.mutate(() => updatePeopleIdentificationPolicy(policy))}
                  >
                    {t`Save policy`}
                  </button>
                </Section>

                <Section
                  title={t`Relationship review`}
                  description={t`Confirming adds a Core image-to-performer relationship. Rejecting records durable evidence so the plugin does not repeat the same suggestion.`}
                >
                  <LibrarySelect
                    libraries={librariesQuery.data}
                    value={libraryId}
                    className="block"
                    onChange={setLibraryId}
                  />
                  {proposals.length === 0 ? (
                    <p className="text-sm text-pearl-500">{t`No proposals need review.`}</p>
                  ) : (
                    <ul className="divide-y divide-noir-700">
                      {proposals.map((proposal) => (
                        <li
                          key={proposal.id}
                          className="flex flex-col gap-3 py-3 sm:flex-row sm:items-center sm:justify-between"
                        >
                          <div className="min-w-0 text-sm">
                            <p className="truncate text-pearl-200">{t`Image ${proposal.targetId} → performer ${proposal.entityId}`}</p>
                            <p className="mt-1 text-xs text-pearl-500">{t`Confidence ${percentFormat.format(proposal.confidence)} · separation ${scoreFormat.format(proposal.separation)}`}</p>
                          </div>
                          <div className="flex gap-2">
                            <button
                              className={actionClass}
                              aria-label={t`Confirm proposal`}
                              disabled={mutation.isPending}
                              onClick={() =>
                                mutation.mutate(() =>
                                  reviewRelationshipProposal(proposal, 'confirmed')
                                )
                              }
                            >{t`Confirm`}</button>
                            <button
                              className={quietActionClass}
                              aria-label={t`Reject proposal`}
                              disabled={mutation.isPending}
                              onClick={() =>
                                mutation.mutate(() =>
                                  reviewRelationshipProposal(proposal, 'rejected')
                                )
                              }
                            >{t`Reject`}</button>
                          </div>
                        </li>
                      ))}
                    </ul>
                  )}
                  {proposalsQuery.hasNextPage ? (
                    <button
                      className={quietActionClass}
                      disabled={proposalsQuery.isFetchingNextPage}
                      onClick={() => void proposalsQuery.fetchNextPage()}
                    >{t`Load more proposals`}</button>
                  ) : null}
                </Section>

                <Section
                  title={t`Identity seed`}
                  description={t`Use only an approved, single-person portrait. The local inference worker verifies face count and quality before creating references.`}
                >
                  {portraits.map((item) => (
                    <div
                      key={`${item.imageId}:${item.performerId}:${item.evidenceDigest}`}
                      className="flex flex-wrap items-center justify-between gap-3 border-b border-noir-700 pb-3 text-sm"
                    >
                      <span className="text-pearl-300">{t`${item.providerName} portrait ${item.imageId} · performer ${item.performerId}`}</span>
                      <button
                        className={quietActionClass}
                        aria-label={t`Use portrait evidence`}
                        onClick={() =>
                          setSeed({
                            performerId: item.performerId,
                            imageId: item.imageId,
                            evidenceDigest: item.evidenceDigest,
                          })
                        }
                      >{t`Use portrait evidence`}</button>
                    </div>
                  ))}
                  {portraitsQuery.hasNextPage ? (
                    <button
                      className={quietActionClass}
                      disabled={portraitsQuery.isFetchingNextPage}
                      onClick={() => void portraitsQuery.fetchNextPage()}
                    >{t`Load more portraits`}</button>
                  ) : null}
                  <div className="grid gap-3 sm:grid-cols-2">
                    <Field
                      label={t`Performer ID`}
                      value={seed.performerId}
                      onChange={() => undefined}
                      readOnly
                    />
                    <Field
                      label={t`Image ID`}
                      value={seed.imageId}
                      onChange={() => undefined}
                      readOnly
                    />
                    <div className="sm:col-span-2">
                      <Field
                        label={t`Provider evidence digest`}
                        value={seed.evidenceDigest}
                        onChange={() => undefined}
                        readOnly
                      />
                    </div>
                  </div>
                  <button
                    className={actionClass}
                    disabled={
                      mutation.isPending ||
                      !libraryId ||
                      !seed.performerId ||
                      !seed.imageId ||
                      seed.evidenceDigest.length !== 64
                    }
                    onClick={() =>
                      runTask('seed-identity', {
                        libraryId,
                        performerId: seed.performerId,
                        imageId: seed.imageId,
                        providerEvidenceDigest: seed.evidenceDigest,
                      })
                    }
                  >{t`Seed identity`}</button>
                </Section>

                <ClusterReviewPanel
                  clusters={clusters}
                  libraryId={libraryId}
                  pending={mutation.isPending}
                  numberFormat={numberFormat}
                  statusLabel={statusLabel}
                  runTask={runTask}
                  operate={(operation) => mutation.mutate(operation)}
                  onNotice={setOperationNotice}
                />
                {clustersQuery.hasNextPage ? (
                  <button
                    className={quietActionClass}
                    disabled={clustersQuery.isFetchingNextPage}
                    onClick={() => void clustersQuery.fetchNextPage()}
                  >{t`Load more clusters`}</button>
                ) : null}

                <ModelLifecyclePanel
                  libraryId={libraryId}
                  models={statusQuery.data.models ?? []}
                  pending={mutation.isPending}
                  calibration={policy}
                  runTask={runTask}
                  statusLabel={statusLabel}
                />

                <BackgroundWorkPanel
                  jobs={jobsQuery.data ?? []}
                  pending={mutation.isPending}
                  numberFormat={numberFormat}
                  statusLabel={statusLabel}
                  operate={(operation) => mutation.mutate(operation)}
                />

                <Section
                  title={t`Maintenance and evidence`}
                  description={t`Compaction removes bounded tombstoned vector rows. Review evidence remains path-free and does not expose face vectors.`}
                >
                  <button
                    className={quietActionClass}
                    disabled={mutation.isPending}
                    onClick={() => runTask('compact', { limit: 1000 })}
                  >{t`Compact up to 1,000 tombstones`}</button>
                  <details className="text-sm text-pearl-400">
                    <summary className="cursor-pointer py-2">{t`Recent evidence and decisions`}</summary>
                    <ul className="mt-2 space-y-2">
                      {evidence.map((item) => (
                        <li key={item.id}>
                          {reasonLabel(item.reason)} · {statusLabel(item.status)} · {item.imageId}
                        </li>
                      ))}
                      {reviews.map((item) => (
                        <li key={item.decisionKey}>
                          {statusLabel(item.decision)} · {item.performerId}
                        </li>
                      ))}
                    </ul>
                    {evidenceQuery.hasNextPage || reviewsQuery.hasNextPage ? (
                      <button
                        className={quietActionClass}
                        disabled={
                          evidenceQuery.isFetchingNextPage || reviewsQuery.isFetchingNextPage
                        }
                        onClick={() => {
                          if (evidenceQuery.hasNextPage) void evidenceQuery.fetchNextPage();
                          if (reviewsQuery.hasNextPage) void reviewsQuery.fetchNextPage();
                        }}
                      >{t`Load more evidence`}</button>
                    ) : null}
                  </details>
                </Section>
              </>
            ) : null}

            <ProtectedDataLifecyclePanel
              pending={mutation.isPending}
              operate={(operation) => mutation.mutate(operation)}
            />
          </>
        )}
      </div>
    </section>
  );
};

export default PeopleIdentificationAdmin;
