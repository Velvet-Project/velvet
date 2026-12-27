import React, {
  createContext,
  useContext,
  useState,
  useEffect,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useSyncExternalStore,
} from 'react';
import { t } from '@lingui/core/macro';
import { setSessionMode, getSessionMode, knownFor } from '../../modules/user-data/sessionMode';
import type { SessionMode } from '../../modules/user-data/sessionMode';
import { moveBrowserHistoryToCore } from '../../modules/user-data/viewingHistory';
import {
  getUserPreferences,
  readKnownPreferences,
  resolveUserPreferences,
  setUserPreferences,
  loadPreferencesFromCore,
  learnPersonalizationPinRequired,
  capturePersonalizationAccount,
  personalizationAccountCurrent,
  type KnownPreferences,
  type PersonalizationAccount,
  type RecommendationMode,
} from '../../utils/userPreferences';
import { moveBrowserFavoritesToCore } from '../../utils/favorites';
import { clearAccountUserData } from '../../utils/clearAccountData';
import type { ContentFilter, VRFilter, WatchedSceneVisibility } from '../../types/filters';
import {
  getPersonalizationTransition,
  getRecommendationSessionMode,
} from '../../platform/discovery/personalization';
import { useSessionAuth } from './SessionAuthProvider';
import { accountSubject } from '../../platform/query/accountSubject';
import {
  AccountChangedError,
  accountEpoch,
  accountState,
  accountSwitchNotice,
  accountSyncAvailable,
  dismissAccountSwitchNotice,
  subscribeAccountEpoch,
  subscribeAccountState,
} from '../../modules/user-data/accountSync';
import {
  dismissDroppedWriteNotice,
  droppedWriteNotice,
} from '../../modules/user-data/clearGenerations';
import {
  applyVisualSettingsChange,
  type QueuedVisualSettingsChange,
  type VisualSettings,
  type VisualSettingsShownChange,
} from '../../utils/visualSettings';
import {
  editPersistedExcludedEntities,
  getInitialVisualSettingsFor,
  loadPersistedVisualSettingsState,
  savePersistedVisualSettings,
  type ExcludedEntitiesEdit,
  type VisualSettingsWrite,
} from '../../platform/settings/settingsPersistence';
import {
  knownSubjectDigest,
  resolveAccountBucket,
  subjectDigest,
  subscribeAccountChanges,
} from '../../modules/user-data/accountBuckets';
import {
  ReducedMotionContext,
  useWebMotionPolicy,
  type MotionPreference,
} from '../../platform/velvet/webMotionPolicy';
import { useVisualSettingsEffects } from '../../hooks/useVisualSettingsEffects';
import {
  EXCLUDED_ENTITY_LIMITS,
  type ExcludedEntities,
  type ExcludedEntity,
  type ExcludedEntityType,
} from '../../platform/settings/entityExclusions';

const debugLog = (...args: unknown[]) => {
  if (import.meta.env.DEV) {
    console.log(...args);
  }
};

export type ThumbnailSize = 'small' | 'medium' | 'large';

export type VideoPlayerType = 'native' | 'vidstack';

type ScalarVisualField = Exclude<keyof VisualSettings, 'excludedEntities' | 'updatedAt'>;

/** One change the user made here that is not yet part of the confirmed settings. */
interface ShownEdit {
  id: number;
  change: VisualSettingsShownChange & { field: keyof VisualSettings };
  /** The journal entry's sequence once the journal took it, and when that was learned. */
  sequence: number | null;
  queuedAt: number | null;
}

/**
 * The visual settings of one account session (the account in one account epoch):
 *
 * - `base`: the confirmed settings, what the account holds where it is stored (the server's
 *   acknowledged document, never the journal's projection);
 * - `queued`: the changes the account journal will still send, in order (from any tab);
 * - `edits`: this provider's own changes not yet confirmed, in the order made.
 *
 * What is shown is base, then the journal's changes, then the own changes the journal does
 * not hold yet, replayed in that order. A change leaves `edits` by its outcome or by what the
 * journal reports for its sequence (acknowledged: gone from the journal; stopped: named in the
 * notice), never by load timing.
 */
interface ShownSettings {
  account: string | null;
  epoch: number;
  base: VisualSettings;
  /** When each field was last confirmed by a save, so an older load never replaces it. */
  confirmedAt: Partial<Record<keyof VisualSettings, number>>;
  queued: QueuedVisualSettingsChange[];
  edits: ShownEdit[];
  /** The settings whose latest change could not be saved, until dismissed or saved. */
  notSaved: (keyof VisualSettings)[];
}

const freshShown = (account: string | null, epoch: number): ShownSettings => ({
  account,
  epoch,
  base: getInitialVisualSettingsFor(account),
  confirmedAt: {},
  queued: [],
  edits: [],
  notSaved: [],
});

// Two changes of the same thing: the same field, or the same excluded entity.
const sameChange = (left: ShownEdit['change'], right: ShownEdit['change']): boolean => {
  if (!('exclusion' in left) || !('exclusion' in right)) return left.field === right.field;
  const id = (edit: ExcludedEntitiesEdit) => ('add' in edit ? edit.add.id : edit.remove);
  return left.exclusion.type === right.exclusion.type && id(left.exclusion) === id(right.exclusion);
};

// Whether a document's own fields show a change: the field holds its value, or the entity is
// (not) in its exclusion list. A field or list the document does not hold shows nothing.
const showsChange = (fields: Record<string, unknown>, change: ShownEdit['change']): boolean => {
  if ('whole' in change) return true;
  if (!('exclusion' in change))
    return (
      change.field in fields &&
      JSON.stringify(fields[change.field]) === JSON.stringify(change.value)
    );
  const { exclusion } = change;
  const container = fields.excludedEntities;
  const list =
    container && typeof container === 'object' && !Array.isArray(container)
      ? (container as Record<string, unknown>)[exclusion.type]
      : undefined;
  if (!Array.isArray(list)) return false;
  const held = list.some(
    (entity) =>
      !!entity &&
      typeof entity === 'object' &&
      (entity as { id?: unknown }).id === ('add' in exclusion ? exclusion.add.id : exclusion.remove)
  );
  return 'add' in exclusion ? held : !held;
};

const shownFrom = (state: ShownSettings): VisualSettings => {
  const inJournal = new Set(state.queued.map((entry) => entry.sequence));
  const settings = [
    ...state.queued.flatMap((entry) => entry.changes),
    ...state.edits
      .filter((edit) => edit.sequence === null || !inJournal.has(edit.sequence))
      .map((edit) => edit.change),
  ].reduce(applyVisualSettingsChange, state.base);
  return {
    ...settings,
    vrFilter: settings.vrFilter || 'all',
    watchedSceneVisibility: settings.watchedSceneVisibility || 'show',
  };
};

// The edit leaves the list; its setting is named unless a later change of it replaced it.
const withoutFailedEdit = (state: ShownSettings, edit: ShownEdit): ShownSettings => {
  const others = state.edits.filter((item) => item.id !== edit.id);
  const superseded = others.some(
    (item) => item.id > edit.id && sameChange(item.change, edit.change)
  );
  const field = edit.change.field;
  return {
    ...state,
    edits: others,
    queued: state.queued.filter((entry) => entry.sequence !== edit.sequence),
    notSaved:
      superseded || state.notSaved.includes(field) ? state.notSaved : [...state.notSaved, field],
  };
};

interface SettingsContextType {
  motionPreference: MotionPreference;
  setMotionPreference: (preference: MotionPreference) => void;
  thumbnailSize: ThumbnailSize;
  setThumbnailSize: (size: ThumbnailSize) => void;
  videoPreviewEnabled: boolean;
  setVideoPreviewEnabled: (enabled: boolean) => void;
  easterEggsEnabled: boolean;
  setEasterEggsEnabled: (enabled: boolean) => void;
  personalizedSuggestionsEnabled: boolean;
  blurImagesEnabled: boolean;
  setBlurImagesEnabled: (enabled: boolean) => void;
  contentCategory: ContentFilter;
  setContentCategory: (filter: ContentFilter) => void;
  vrFilter: VRFilter;
  setVRFilter: (filter: VRFilter) => void;
  watchedSceneVisibility: WatchedSceneVisibility;
  setWatchedSceneVisibility: (visibility: WatchedSceneVisibility) => void;
  sessionMode: SessionMode;
  // Simplified 3-state recommendation system
  recommendationMode: RecommendationMode;
  // `account`: the account a personalization PIN check was made for; the change is refused
  // (AccountChangedError) unless it is still the one signed in.
  setRecommendationMode: (
    mode: RecommendationMode,
    account?: PersonalizationAccount,
    options?: { unlockPersonalization?: boolean }
  ) => void;
  clearUserData: () => Promise<void>;
  // Video player type
  videoPlayerType: VideoPlayerType;
  setVideoPlayerType: (type: VideoPlayerType) => void;
  excludedEntities: ExcludedEntities;
  addExcludedEntity: (type: ExcludedEntityType, entity: ExcludedEntity) => void;
  removeExcludedEntity: (type: ExcludedEntityType, id: string) => void;
  /** The settings whose latest change could not be saved, until dismissed or saved. */
  settingsNotSaved: (keyof VisualSettings)[];
  dismissSettingsNotice: () => void;
}

const SettingsContext = createContext<SettingsContextType | undefined>(undefined);

// The names the Settings page gives these settings.
const settingLabel = (field: keyof VisualSettings): string => {
  switch (field) {
    case 'motionPreference':
      return t`Motion`;
    case 'thumbnailSize':
      return t`Thumbnail size`;
    case 'videoPreviewEnabled':
      return t`Hover previews`;
    case 'easterEggsEnabled':
      return t`Easter eggs`;
    case 'blurImagesEnabled':
      return t`Blur images`;
    case 'contentCategory':
      return t`Content type`;
    case 'vrFilter':
      return t`Video type`;
    case 'watchedSceneVisibility':
      return t`Watched scenes`;
    case 'videoPlayerType':
      return t`Video player`;
    case 'excludedEntities':
      return t`Exclusions`;
    default:
      return field;
  }
};

// eslint-disable-next-line react-refresh/only-export-components
export const useSettings = () => {
  const context = useContext(SettingsContext);
  if (!context) {
    throw new Error('useSettings must be used within a SettingsProvider');
  }
  return context;
};

interface SettingsProviderProps {
  children: React.ReactNode;
}

/** What stands in for a refused answer replaces nothing this page has read or the person has chosen,
 * neither what is saved nor what is shown. */
const canReplace = (known: KnownPreferences): boolean =>
  !known.provisional || knownFor !== accountEpoch();

export const SettingsProvider: React.FC<SettingsProviderProps> = ({ children }) => {
  const { isAuthenticated, user } = useSessionAuth();
  const subject = accountSubject(user);

  // The visual settings shown belong to one account session. They are keyed by the account
  // during render: when the account changes, the next render already shows the new account's
  // own initial settings (its tab cache, else this browser's), so no frame ever commits
  // another account's settings. A new session of the same account (a later sign-in, seen
  // through the account epoch) starts afresh too.
  // The account epoch is reactive: a re-session of the same account (sign-out and back, an
  // expired session, another tab's account change) moves it on without changing the subject,
  // and starts a fresh session here as well.
  const epoch = useSyncExternalStore(subscribeAccountEpoch, accountEpoch, accountEpoch);
  const [shown, setShown] = useState<ShownSettings>(() => freshShown(subject, epoch));
  let current = shown;
  if (shown.account !== subject || shown.epoch !== epoch) {
    current = freshShown(subject, epoch);
    setShown(current);
  }
  const visual = useMemo(() => shownFrom(current), [current]);
  // For event handlers and async completions, which run after the render they belong to.
  const accountRef = useRef(subject);
  useLayoutEffect(() => {
    accountRef.current = subject;
  });
  const clock = useRef(0);

  const {
    motionPreference,
    thumbnailSize,
    videoPreviewEnabled,
    easterEggsEnabled,
    blurImagesEnabled,
    contentCategory,
    vrFilter,
    watchedSceneVisibility,
    videoPlayerType,
    excludedEntities,
  } = visual;
  const excludedRef = useRef(excludedEntities);
  useLayoutEffect(() => {
    excludedRef.current = excludedEntities;
  });
  const reducedMotion = useWebMotionPolicy(motionPreference);

  // Only the session a completion belongs to is updated: the same account, in the same
  // account epoch (an earlier session of the same account is another session).
  const updateSession = useCallback(
    (account: string | null, epoch: number, update: (state: ShownSettings) => ShownSettings) =>
      setShown((state) =>
        state.account === account && state.epoch === epoch && accountEpoch() === epoch
          ? update(state)
          : state
      ),
    []
  );

  // Derived from userPreferences — no separate useState needed
  // (userPreferences state is the single source of truth)

  const [sessionMode, setSessionModeState] = useState<SessionMode>(getSessionMode);

  // New user preference states
  const [userPreferences, setUserPreferencesState] = useState(() => getUserPreferences());
  // Moves each time the current account's preferences become known.
  const [knownRevision, setKnownRevision] = useState(0);

  // Derived from userPreferences — replaces separate useState
  const personalizedSuggestionsEnabled = userPreferences.recommendationMode !== 'off';

  useVisualSettingsEffects({ blurImagesEnabled });

  // A change is shown at once as an outstanding edit. Saved, it becomes confirmed; queued in
  // the account journal, it stays shown; failed, it leaves the list (what is shown is
  // replayed without it) and the setting is named in the notice, unless a later change of
  // the same thing already replaced it.
  const startEdit = useCallback(
    (change: ShownEdit['change'], save: () => Promise<VisualSettingsWrite | void>) => {
      const account = accountRef.current;
      const epoch = accountEpoch();
      const edit: ShownEdit = { id: ++clock.current, change, sequence: null, queuedAt: null };
      updateSession(account, epoch, (state) => ({ ...state, edits: [...state.edits, edit] }));
      void save().then((result) => {
        if (!result) return;
        const settledAt = ++clock.current;
        updateSession(account, epoch, (state) => {
          const own = state.edits.find((item) => item.id === edit.id);
          if (!own) return state;
          const sequence = result.sequence ?? own.sequence;
          if (result.outcome === 'failed') return withoutFailedEdit(state, { ...own, sequence });
          if (result.outcome === 'queued')
            return {
              ...state,
              edits: state.edits.map((item) =>
                item.id === edit.id ? { ...item, sequence, queuedAt: settledAt } : item
              ),
            };
          const field = change.field;
          return {
            ...state,
            base:
              'exclusion' in change && result.settings
                ? { ...state.base, excludedEntities: result.settings.excludedEntities }
                : applyVisualSettingsChange(state.base, change),
            confirmedAt: { ...state.confirmedAt, [field]: settledAt },
            queued: state.queued.filter((entry) => entry.sequence !== sequence),
            edits: state.edits.filter((item) => item.id !== edit.id),
            notSaved: state.notSaved.filter((item) => item !== field),
          };
        });
      });
    },
    [updateSession]
  );

  // Changes made as an account another one then replaced in this browser were not saved.
  const [accountSwitched, setAccountSwitched] = useState(accountSwitchNotice);
  // Changes dropped because their data was cleared on another device (settings, favorites,
  // resume points and the rest).
  const [droppedWrites, setDroppedWrites] = useState(droppedWriteNotice);
  useEffect(() => {
    const update = () => {
      setAccountSwitched(accountSwitchNotice());
      setDroppedWrites(droppedWriteNotice());
    };
    update();
    window.addEventListener('velvet-account-sync', update);
    return () => window.removeEventListener('velvet-account-sync', update);
  }, []);

  const dismissSettingsNotice = useCallback(
    () => setShown((state) => (state.notSaved.length ? { ...state, notSaved: [] } : state)),
    []
  );

  // Load the chosen account home; browser-only settings require explicit import.
  useEffect(() => {
    let active = true,
      started = 0,
      applied = 0;
    const account = subject;
    // The account's tab cache can be shown once its digest is known, if nothing replaced the
    // initial settings first.
    if (account && !knownSubjectDigest(account)) {
      void subjectDigest(account).then(() => {
        if (active && applied === 0)
          updateSession(account, epoch, (state) =>
            state.edits.length || state.queued.length || Object.keys(state.confirmedAt).length
              ? state
              : { ...state, base: getInitialVisualSettingsFor(account) }
          );
      });
    }
    if (!isAuthenticated)
      return () => {
        active = false;
      };
    const loads = new Set<AbortController>();
    // Unmounting, a change of account, sign-out and another tab's account change all stop
    // the loads in flight, down to their requests.
    const abortLoads = () => {
      for (const load of loads) load.abort();
      loads.clear();
    };

    let refreshing = false;
    let refreshQueued = false;
    const loadAccountSettings = async (refreshPreferences: boolean) => {
      const controller = new AbortController();
      if (refreshPreferences) refreshing = true;
      loads.add(controller);
      const request = ++started;
      const startedAt = ++clock.current;
      try {
        // Loading an account never uploads browser-only settings.
        const loaded = await loadPersistedVisualSettingsState({ signal: controller.signal });
        // Nothing usable (or a newer load already shown): keep what is displayed.
        if (controller.signal.aborted || !loaded || request < applied) return;
        applied = request;
        updateSession(account, epoch, (state) => {
          const base = { ...state.base };
          if (loaded.confirmed)
            for (const field of Object.keys(loaded.confirmed) as (keyof VisualSettings)[])
              if (field !== 'updatedAt' && (state.confirmedAt[field] ?? 0) <= startedAt)
                (base as Record<string, unknown>)[field] = loaded.confirmed[field];
          let next: ShownSettings = { ...state, base, queued: loaded.queued };
          // An own change the journal took before this load started leaves by what the journal
          // says of it: stopped, it is named as not saved; gone, it was acknowledged.
          for (const edit of state.edits) {
            if (edit.sequence === null || edit.queuedAt === null || edit.queuedAt >= startedAt)
              continue;
            if (loaded.stopped.includes(edit.sequence)) next = withoutFailedEdit(next, edit);
            else if (!loaded.queued.some((entry) => entry.sequence === edit.sequence)) {
              // Gone from the journal: acknowledged only if the confirmed settings show it
              // (it may have been discarded, here or in another tab, or replaced by the
              // server's version); unknown confirmed settings decide nothing yet.
              if (!loaded.acknowledged) continue;
              if (!showsChange(loaded.acknowledged, edit.change))
                next = withoutFailedEdit(next, edit);
              else
                next = {
                  ...next,
                  edits: next.edits.filter((item) => item.id !== edit.id),
                  notSaved: next.notSaved.filter((field) => field !== edit.change.field),
                };
            }
          }
          return next;
        });

        if (refreshPreferences && accountSyncAvailable()) await loadPreferencesFromCore();
        debugLog('Visual settings loaded');
      } catch (e) {
        if (!controller.signal.aborted) console.warn('Visual settings could not be loaded:', e);
      } finally {
        loads.delete(controller);
        if (refreshPreferences) refreshing = false;
        if (refreshPreferences && active && !controller.signal.aborted && refreshQueued) {
          refreshQueued = false;
          refresh();
        }
      }
    };

    // Sync can become available while the initial identity check is still pending.
    // Coalesce only sync refreshes, with one trailing read for changes during a refresh.
    const refresh = () => {
      if (!accountSyncAvailable()) return;
      if (refreshing) refreshQueued = true;
      else void loadAccountSettings(true);
    };
    window.addEventListener('velvet-account-sync', refresh);
    const stopAccountChanges = subscribeAccountChanges(abortLoads);
    // SessionAuthProvider already owns the initial preference read.
    void loadAccountSettings(false);
    return () => {
      active = false;
      abortLoads();
      stopAccountChanges();
      window.removeEventListener('velvet-account-sync', refresh);
    };
  }, [isAuthenticated, subject, epoch, updateSession]);

  // A setting set to one value, saved as that one field.
  const setVisualField = useCallback(
    <K extends ScalarVisualField>(field: K, value: VisualSettings[K]) =>
      startEdit({ field, value } as ShownEdit['change'], () =>
        savePersistedVisualSettings({ [field]: value } as Partial<VisualSettings>)
      ),
    [startEdit]
  );

  const setMotionPreference = useCallback(
    (preference: MotionPreference) => setVisualField('motionPreference', preference),
    [setVisualField]
  );

  const setThumbnailSize = useCallback(
    (size: ThumbnailSize) => setVisualField('thumbnailSize', size),
    [setVisualField]
  );

  const setVideoPreviewEnabled = useCallback(
    (enabled: boolean) => setVisualField('videoPreviewEnabled', enabled),
    [setVisualField]
  );

  const setEasterEggsEnabled = useCallback(
    (enabled: boolean) => setVisualField('easterEggsEnabled', enabled),
    [setVisualField]
  );

  const setBlurImagesEnabled = useCallback(
    (enabled: boolean) => setVisualField('blurImagesEnabled', enabled),
    [setVisualField]
  );

  const setContentCategory = useCallback(
    (filter: ContentFilter) => setVisualField('contentCategory', filter),
    [setVisualField]
  );

  const setVRFilter = useCallback(
    (filter: VRFilter) => setVisualField('vrFilter', filter),
    [setVisualField]
  );

  const setWatchedSceneVisibility = useCallback(
    (visibility: WatchedSceneVisibility) => setVisualField('watchedSceneVisibility', visibility),
    [setVisualField]
  );

  const setVideoPlayerType = useCallback(
    (type: VideoPlayerType) => setVisualField('videoPlayerType', type),
    [setVisualField]
  );

  // An exclusion edit adds or removes one entity, saved as that one membership edit over the
  // list the account holds where it is written; the list shown is never saved.
  const editExclusions = useCallback(
    (exclusion: ExcludedEntitiesEdit) =>
      startEdit({ field: 'excludedEntities', exclusion }, () =>
        editPersistedExcludedEntities(exclusion)
      ),
    [startEdit]
  );

  // A full list takes no new block: catalog reads would leave it out. Only the person's own
  // action is refused; blocks synced from elsewhere are kept, and shown as not working.
  const addExcludedEntity = useCallback(
    (type: ExcludedEntityType, entity: ExcludedEntity) => {
      if (excludedRef.current[type].length < EXCLUDED_ENTITY_LIMITS[type])
        editExclusions({ type, add: entity });
    },
    [editExclusions]
  );

  const removeExcludedEntity = useCallback(
    (type: ExcludedEntityType, id: string) => editExclusions({ type, remove: id }),
    [editExclusions]
  );

  // Simplified recommendation mode management
  const setRecommendationMode = useCallback(
    async (
      mode: RecommendationMode,
      account?: PersonalizationAccount,
      options?: { unlockPersonalization?: boolean }
    ) => {
      const previousMode = userPreferences.recommendationMode;
      const transition = getPersonalizationTransition({
        previousMode,
        nextMode: mode,
        isAuthenticated,
      });
      const updatedPrefs = setUserPreferences({ recommendationMode: mode }, account, options);
      setUserPreferencesState(updatedPrefs);

      // Switching off keeps the account's viewing history; the ghost session below stops
      // recording, and only clearUserData deletes.
      if (transition.moveBrowserHistoryToCore || transition.moveBrowserFavoritesToCore) {
        try {
          if (transition.moveBrowserHistoryToCore) {
            await moveBrowserHistoryToCore();
          }
          if (transition.moveBrowserFavoritesToCore) {
            await moveBrowserFavoritesToCore();
          }
        } catch (e) {
          console.warn('Failed to move browser data into Velvet Core:', e);
        }
      }

      setSessionMode(transition.sessionMode);
      setSessionModeState(transition.sessionMode);

      // personalizedSuggestionsEnabled is now derived from userPreferences.recommendationMode,
      // so no separate state update is needed.

      // Dispatch event to update other components
      window.dispatchEvent(new Event('userPreferencesChanged'));
    },
    [isAuthenticated, userPreferences.recommendationMode]
  );

  // Update user ID and handle auth state changes. The automatic mode transitions act only on the
  // known preferences of the account signed in now (signed-out use included), and only once the
  // shown state is that value: never on what another account showed, nor on the defaults shown
  // while the account's preferences are not known.
  useEffect(() => {
    const signedIn = isAuthenticated && !!user?.profile?.sub;
    try {
      if (signedIn) localStorage.setItem('oidc_sub', user!.profile!.sub!);
    } catch {
      // The session and its settings can still be used when browser storage is unavailable.
    }
    const known = readKnownPreferences();
    if (
      !known ||
      // What the browser says instead of a refused answer is not carried over to the account.
      known.provisional ||
      known.account.subject !== (signedIn ? accountSubject(user) : null) ||
      known.preferences.recommendationMode !== userPreferences.recommendationMode
    )
      return;
    // Auto-upgrade to account mode if user is currently in local mode and gets authenticated
    // Written for the very account these known preferences belong to (refused if it changed).
    if (signedIn && known.preferences.recommendationMode === 'local')
      setRecommendationMode('account', known.account).catch(() => undefined);
    // User logged out - downgrade to local if they were using account mode
    if (!signedIn && known.preferences.recommendationMode === 'account')
      setRecommendationMode('local', known.account).catch(() => undefined);
  }, [
    isAuthenticated,
    knownRevision,
    setRecommendationMode,
    user,
    userPreferences.recommendationMode,
  ]);

  const clearUserData = useCallback(async () => {
    // The account the clear was asked for, and its bucket, resolved once from that account itself.
    // Every helper is given that account and deletes only what it names; each checks the account is
    // still the one signed in before it deletes, and each server request is sent only while it is
    // (AccountChangedError otherwise). So a sign-in or sign-out meanwhile never clears, switches
    // off or relocks another account, signed-out use included.
    const account = capturePersonalizationAccount();
    const stillCurrent = () => {
      if (!personalizationAccountCurrent(account)) throw new AccountChangedError();
    };
    try {
      // The explicit clear deletes everything; switching off alone never does.
      await clearAccountUserData(await resolveAccountBucket(account));
      stillCurrent();

      // Then switch off, which deletes nothing more.
      await setRecommendationMode('off', account);

      window.dispatchEvent(new Event('viewingHistoryUpdated'));
    } catch (e) {
      console.error('Failed to clear user data:', e);
      throw e;
    }
  }, [setRecommendationMode]);

  // Preferences are acted on only once they are known: the tab knows its account, and that
  // account's own preferences were read from its home. Until then the defaults are shown, but
  // nothing is reconciled from them (no session mode). A known "off" sets the ghost session, so
  // nothing is recorded; it keeps the account's history.
  const applyKnownPreferences = useCallback((known: KnownPreferences) => {
    if (!canReplace(known)) return;
    const prefs = known.preferences;
    setUserPreferencesState(prefs);
    // The automatic mode transitions run again whenever preferences become known, even when
    // the mode shown does not change (a known 'local' over a shown 'local').
    setKnownRevision((revision) => revision + 1);
    const nextSessionMode = getRecommendationSessionMode(prefs.recommendationMode);
    setSessionMode(nextSessionMode, known.provisional);
    setSessionModeState(nextSessionMode);
  }, []);
  // Whenever this tab comes to know its account (signed in, or signed out), its preferences are
  // read again once its bucket is resolved.
  const accountStateNow = useSyncExternalStore(subscribeAccountState, accountState, accountState);
  useEffect(() => {
    let current = true;
    void resolveUserPreferences().then((prefs) => {
      if (current && prefs) applyKnownPreferences(prefs);
    });
    return () => {
      current = false;
    };
  }, [accountStateNow, applyKnownPreferences]);
  // Whether this deployment requires its personalization PIN decides whether this device's
  // personalization lock applies; learned for each signed-in account state. A failed read
  // keeps the last answer this device recorded.
  useEffect(() => {
    if (!isAuthenticated) return;
    learnPersonalizationPinRequired().catch(() => undefined);
  }, [accountStateNow, isAuthenticated]);
  // Listen for external session mode and preference changes
  useEffect(() => {
    const handleStorageChange = () => {
      const currentMode = getSessionMode();
      setSessionModeState(currentMode);
      // Re-read user preferences so derived personalizedSuggestionsEnabled stays in sync
      const known = readKnownPreferences();
      if (known && canReplace(known)) setUserPreferencesState(known.preferences);
    };

    // Preferences loaded or changed for this tab's account (any home): shown and acted on once
    // known.
    const handlePreferencesChanged = () => {
      const known = readKnownPreferences();
      if (known) applyKnownPreferences(known);
    };

    window.addEventListener('storage', handleStorageChange);
    window.addEventListener('userPreferencesChanged', handlePreferencesChanged);
    return () => {
      window.removeEventListener('storage', handleStorageChange);
      window.removeEventListener('userPreferencesChanged', handlePreferencesChanged);
    };
  }, [applyKnownPreferences]);

  const value = useMemo<SettingsContextType>(
    () => ({
      motionPreference,
      setMotionPreference,
      thumbnailSize,
      setThumbnailSize,
      videoPreviewEnabled,
      setVideoPreviewEnabled,
      easterEggsEnabled,
      setEasterEggsEnabled,
      personalizedSuggestionsEnabled,
      blurImagesEnabled,
      setBlurImagesEnabled,
      contentCategory,
      setContentCategory,
      vrFilter,
      setVRFilter,
      watchedSceneVisibility,
      setWatchedSceneVisibility,
      sessionMode,
      // Simplified 3-state system
      recommendationMode: userPreferences.recommendationMode,
      setRecommendationMode,
      clearUserData,
      // Video player type
      videoPlayerType,
      setVideoPlayerType,
      excludedEntities,
      addExcludedEntity,
      removeExcludedEntity,
      settingsNotSaved: current.notSaved,
      dismissSettingsNotice,
    }),
    [
      motionPreference,
      setMotionPreference,
      thumbnailSize,
      setThumbnailSize,
      videoPreviewEnabled,
      setVideoPreviewEnabled,
      easterEggsEnabled,
      setEasterEggsEnabled,
      personalizedSuggestionsEnabled,
      blurImagesEnabled,
      setBlurImagesEnabled,
      contentCategory,
      setContentCategory,
      vrFilter,
      setVRFilter,
      watchedSceneVisibility,
      setWatchedSceneVisibility,
      sessionMode,
      userPreferences.recommendationMode,
      setRecommendationMode,
      clearUserData,
      videoPlayerType,
      setVideoPlayerType,
      excludedEntities,
      addExcludedEntity,
      removeExcludedEntity,
      current.notSaved,
      dismissSettingsNotice,
    ]
  );

  return (
    <SettingsContext.Provider value={value}>
      <ReducedMotionContext.Provider value={reducedMotion}>
        {children}
      </ReducedMotionContext.Provider>
      {accountSwitched && (
        <div
          role="alert"
          className="fixed bottom-20 left-1/2 z-50 flex -translate-x-1/2 items-center gap-3 rounded-md border border-noir-600 bg-noir-800 px-4 py-3 text-sm text-pearl-100 shadow-lg"
        >
          {t`Changes made as the previous account were not saved, because another account is now signed in in this browser.`}
          <button
            type="button"
            onClick={dismissAccountSwitchNotice}
            className="rounded-md bg-noir-700 px-2.5 py-1 text-pearl-100 hover:bg-noir-600"
          >
            {t`Dismiss`}
          </button>
        </div>
      )}
      {droppedWrites && (
        <div
          role="alert"
          className="fixed bottom-32 left-1/2 z-50 flex -translate-x-1/2 items-center gap-3 rounded-md border border-noir-600 bg-noir-800 px-4 py-3 text-sm text-pearl-100 shadow-lg"
        >
          {t`A change was not saved, because this data was cleared on another device.`}
          <button
            type="button"
            onClick={dismissDroppedWriteNotice}
            className="rounded-md bg-noir-700 px-2.5 py-1 text-pearl-100 hover:bg-noir-600"
          >
            {t`Dismiss`}
          </button>
        </div>
      )}
      {current.notSaved.length > 0 && (
        <div
          role="alert"
          className="fixed bottom-4 left-1/2 z-50 flex -translate-x-1/2 items-center gap-3 rounded-md border border-noir-600 bg-noir-800 px-4 py-3 text-sm text-pearl-100 shadow-lg"
        >
          {t`These settings could not be saved, so they were undone: ${current.notSaved
            .map(settingLabel)
            .join(', ')}`}
          <button
            type="button"
            onClick={dismissSettingsNotice}
            className="rounded-md bg-noir-700 px-2.5 py-1 text-pearl-100 hover:bg-noir-600"
          >
            {t`Dismiss`}
          </button>
        </div>
      )}
    </SettingsContext.Provider>
  );
};
