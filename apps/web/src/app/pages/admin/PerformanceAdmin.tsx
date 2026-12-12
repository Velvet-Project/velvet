import AdminFields, { AdminTableFrame } from './AdminFields';
import React, { useState } from 'react';
import { t } from '@lingui/core/macro';
import { keepPreviousData, useQuery } from '@tanstack/react-query';

import { getFormattingLocale } from '../../../i18n/formattingLocale';
import type { JourneySummaryWindow } from '../../../platform/admin/performanceApi';
import {
  journeyTimingQuery,
  playbackStartupQuery,
} from '../../../platform/admin/performanceQueries';
import type {
  JourneyName,
  JourneyPlatform,
  PlaybackStartupStage,
} from '../../../platform/velvet/generated';
import PlaybackDeliveryAdmin from './PlaybackDeliveryAdmin';

const WINDOWS: JourneySummaryWindow[] = ['24h', '7d', '30d'];

const windowLabel = (window: JourneySummaryWindow): string => {
  switch (window) {
    case '24h':
      return t`Last 24 hours`;
    case '7d':
      return t`Last 7 days`;
    case '30d':
      return t`Last 30 days`;
  }
};

const windowCaption = (window: JourneySummaryWindow): string => {
  switch (window) {
    case '24h':
      return t`Showing the last 24 hours.`;
    case '7d':
      return t`Showing the last 7 days.`;
    case '30d':
      return t`Showing the last 30 days.`;
  }
};

const journeyLabel = (journey: JourneyName): string => {
  switch (journey) {
    case 'app_ready':
      return t`App ready`;
    case 'browse_page':
      return t`Browse page`;
    case 'search_results':
      return t`Search results`;
    case 'scene_open':
      return t`Scene open`;
    case 'play_first_frame':
      return t`Play to first frame`;
    case 'native_cold_start':
      return t`Native cold start`;
    case 'xr_browse_to_play':
      return t`XR browse to play`;
  }
};

const platformLabel = (platform: JourneyPlatform): string => {
  switch (platform) {
    case 'web':
      return t`Web`;
    case 'ios':
      return 'iOS';
    case 'ipados':
      return 'iPadOS';
    case 'tvos':
      return 'tvOS';
    case 'visionos':
      return 'visionOS';
    case 'macos':
      return 'macOS';
    case 'android':
      return 'Android';
    case 'androidtv':
      return 'Android TV';
    case 'androidxr':
      return 'Android XR';
    case 'quest':
      return 'Quest';
  }
};

const stageLabel = (stage: PlaybackStartupStage['stage']): string => {
  switch (stage) {
    case 'session_to_pipeline':
      return t`Session to pipeline start`;
    case 'pipeline_to_first_segment':
      return t`Pipeline start to first segment`;
    case 'first_segment_to_served':
      return t`First segment to served`;
    case 'session_to_first_served':
      return t`Session to first segment served`;
  }
};

const formatMs = (value: number | null | undefined): string =>
  typeof value === 'number' ? `${Math.round(value).toLocaleString(getFormattingLocale())} ms` : '—';

const cellClass = 'px-3 py-2 text-end tabular-nums text-pearl-200';
const headClass = 'px-3 py-2 text-end font-medium text-pearl-400';

const PerformanceAdmin: React.FC = () => {
  const [window, setWindow] = useState<JourneySummaryWindow>('24h');
  const journeys = useQuery({
    ...journeyTimingQuery(window),
    placeholderData: keepPreviousData,
  });
  const startup = useQuery(playbackStartupQuery());
  const summary = journeys.data?.status === 'ready' ? journeys.data.summary : null;

  const longestP95 = Math.max(1, ...(summary?.journeys.map((item) => item.p95Ms ?? 0) ?? []));
  return (
    <section id="performance" className="admin-section-anchor mt-10 border-t border-noir-700 pt-8">
      <div className="flex flex-wrap items-start justify-between gap-4 [&>div]:min-w-0 [&>div]:flex-[1_1_22rem]">
        <div>
          <h2 className="text-lg font-semibold text-pearl-50">{t`Performance`}</h2>
          <p className="mt-1 max-w-3xl text-sm text-pearl-500">
            {t`Timings by platform. Only durations are collected.`}
          </p>
        </div>
        <label className="flex items-center text-sm text-pearl-400">
          {t`Time window`}
          <select
            value={window}
            aria-label={t`Time window`}
            onChange={(event) => setWindow(event.target.value as JourneySummaryWindow)}
            className="ms-3 min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
          >
            {WINDOWS.map((value) => (
              <option key={value} value={value}>
                {windowLabel(value)}
              </option>
            ))}
          </select>
        </label>
      </div>

      {journeys.isPending ? (
        <p role="status" className="mt-5 text-sm text-pearl-500">{t`Loading journey timings…`}</p>
      ) : null}
      {journeys.isError ? (
        <div role="alert" className="mt-5 text-sm text-crimson-300">
          {t`Journey timings could not be loaded.`}{' '}
          <button type="button" className="underline" onClick={() => void journeys.refetch()}>
            {t`Try again`}
          </button>
        </div>
      ) : null}
      {journeys.data?.status === 'disabled' ? (
        <p className="mt-5 text-sm text-pearl-500">
          {t`Journey timing collection is turned off on this server (VELVET_PERFORMANCE_JOURNEYS=off).`}
        </p>
      ) : null}
      {summary ? (
        <>
          <p className="mt-5 text-xs text-pearl-500">
            {windowCaption(summary.window)}{' '}
            {t`Percentiles appear once a journey has at least five samples.`}
          </p>
          {summary.journeys.length === 0 ? (
            <p className="mt-3 text-sm text-pearl-500">{t`No journeys were recorded in this window.`}</p>
          ) : (
            <AdminTableFrame className="mt-3 overflow-x-auto rounded-md border border-noir-700">
              <table className="w-full text-sm" aria-label={t`Journey timings`}>
                <thead className="border-b border-noir-700 bg-noir-850">
                  <tr>
                    <th scope="col" className="px-3 py-2 text-start font-medium text-pearl-400">
                      {t`Journey`}
                    </th>
                    <th scope="col" className="px-3 py-2 text-start font-medium text-pearl-400">
                      {t`Platform`}
                    </th>
                    <AdminFields labels={[t`Samples`, 'p50', 'p75', 'p95', t`Server p75`]}>
                      <th scope="col" className={headClass}>
                        {t`Samples`}
                      </th>
                      <th scope="col" className={headClass}>
                        p50
                      </th>
                      <th scope="col" className={headClass}>
                        p75
                      </th>
                      <th scope="col" className={headClass}>
                        p95
                      </th>
                      <th scope="col" className={headClass}>
                        {t`Server p75`}
                      </th>
                    </AdminFields>
                  </tr>
                </thead>
                <tbody>
                  {summary.journeys.map((group) => (
                    <tr
                      key={`${group.journey}:${group.platform}`}
                      className="border-b border-noir-700 last:border-0 hover:bg-noir-850"
                    >
                      <td className="px-3 py-2 text-pearl-100">{journeyLabel(group.journey)}</td>
                      <td className="px-3 py-2 text-pearl-300">{platformLabel(group.platform)}</td>
                      <AdminFields labels={[t`Samples`, 'p50', 'p75', 'p95', t`Server p75`]}>
                        <td className={cellClass}>
                          {group.count.toLocaleString(getFormattingLocale())}
                        </td>
                        <td className={cellClass}>{formatMs(group.p50Ms)}</td>
                        <td className={cellClass}>{formatMs(group.p75Ms)}</td>
                        <td className={cellClass}>
                          <span className="relative block min-w-16 py-1 font-medium text-pearl-100">
                            {formatMs(group.p95Ms)}
                            {group.p95Ms != null && (
                              <span
                                aria-hidden="true"
                                className="absolute inset-x-0 bottom-0 h-1 overflow-hidden rounded-full bg-noir-700"
                              >
                                <span
                                  className="block h-full rounded-full bg-crimson-400"
                                  style={{ width: (group.p95Ms / longestP95) * 100 + '%' }}
                                />
                              </span>
                            )}
                          </span>
                        </td>
                        <td className={cellClass}>{formatMs(group.serverP75Ms)}</td>
                      </AdminFields>
                    </tr>
                  ))}
                </tbody>
              </table>
            </AdminTableFrame>
          )}
        </>
      ) : null}

      <h3 className="mt-7 border-t border-noir-700 pt-5 text-base font-semibold text-pearl-100">{t`Server playback startup`}</h3>
      <p className="mt-1 max-w-3xl text-sm text-pearl-500">
        {t`Recent starts since the last server restart.`}
      </p>
      {startup.isPending ? (
        <p
          role="status"
          className="mt-3 text-sm text-pearl-500"
        >{t`Loading playback startup stages…`}</p>
      ) : null}
      {startup.isError ? (
        <p className="mt-3 text-sm text-pearl-500">
          {t`Playback startup stages are not available from this server.`}
        </p>
      ) : null}
      {startup.data && startup.data.sampleCount === 0 ? (
        <p className="mt-3 text-sm text-pearl-500">{t`No playback starts have been recorded yet.`}</p>
      ) : null}
      {startup.data && startup.data.sampleCount > 0 ? (
        <AdminTableFrame className="mt-3 overflow-x-auto rounded-md border border-noir-700">
          <table className="w-full text-sm" aria-label={t`Server playback startup`}>
            <thead className="border-b border-noir-700 bg-noir-850">
              <tr>
                <th scope="col" className="px-3 py-2 text-start font-medium text-pearl-400">
                  {t`Stage`}
                </th>
                <th scope="col" className={headClass}>
                  {t`Samples`}
                </th>
                <AdminFields labels={['p50', 'p75', 'p95']}>
                  <th scope="col" className={headClass}>
                    p50
                  </th>
                  <th scope="col" className={headClass}>
                    p75
                  </th>
                  <th scope="col" className={headClass}>
                    p95
                  </th>
                </AdminFields>
              </tr>
            </thead>
            <tbody>
              {startup.data.stages.map((stage) => (
                <tr
                  key={stage.stage}
                  className="border-b border-noir-700 last:border-0 hover:bg-noir-850"
                >
                  <td className="px-3 py-2 text-pearl-100">{stageLabel(stage.stage)}</td>
                  <td className={cellClass}>{stage.count.toLocaleString(getFormattingLocale())}</td>
                  <AdminFields labels={['p50', 'p75', 'p95']}>
                    <td className={cellClass}>{formatMs(stage.p50Ms)}</td>
                    <td className={cellClass}>{formatMs(stage.p75Ms)}</td>
                    <td className={cellClass}>{formatMs(stage.p95Ms)}</td>
                  </AdminFields>
                </tr>
              ))}
            </tbody>
          </table>
        </AdminTableFrame>
      ) : null}

      <PlaybackDeliveryAdmin />
    </section>
  );
};

export default PerformanceAdmin;
