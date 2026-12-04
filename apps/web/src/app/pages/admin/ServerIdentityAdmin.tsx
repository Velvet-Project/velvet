import { useId, useState, type FormEvent } from 'react';
import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';
import { useAdminMutation } from '../../../platform/admin/adminMutation';
import {
  SERVER_NAME_MAX_LENGTH,
  saveServerIdentityMutation,
  serverIdentityQuery,
} from '../../../platform/admin/serverIdentityApi';

const controlClass =
  'min-h-[44px] w-full max-w-sm rounded-md border border-noir-600 bg-noir-850 px-2 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400';

/** Characters as Core counts them: code points, after trimming. */
const nameLength = (value: string) => Array.from(value.trim()).length;

export default function ServerIdentityAdmin() {
  const headingId = useId();
  const inputId = useId();
  const query = useQuery(serverIdentityQuery());
  const [draft, setDraft] = useState<string | null>(null);
  const save = useAdminMutation(saveServerIdentityMutation, { onSuccess: () => setDraft(null) });
  const value = draft ?? query.data?.serverName ?? '';
  const tooLong = nameLength(value) > SERVER_NAME_MAX_LENGTH;

  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (draft === null || tooLong || save.isPending) return;
    save.mutate({ serverName: draft.trim() });
  };

  return (
    <section className="space-y-3" aria-labelledby={headingId}>
      <h2 id={headingId} className="text-lg font-semibold text-pearl-50">
        {t`Server name`}
      </h2>
      <p className="max-w-2xl text-sm text-pearl-500">
        {t`Signed-in apps show this name in place of the app name. Leave it empty to show the app name. It is never shown before sign-in or in discreet mode.`}
      </p>
      {query.isError && (
        <div role="alert" className="text-sm text-pearl-300">
          {t`Could not load the server name.`}
          <button
            type="button"
            className="ms-3 min-h-[44px] text-crimson-300 underline"
            onClick={() => void query.refetch()}
          >
            {t`Try again`}
          </button>
        </div>
      )}
      {query.isPending && (
        <p role="status" className="text-sm text-pearl-400">
          {t`Loading…`}
        </p>
      )}
      {query.isSuccess && (
        <form aria-labelledby={headingId} className="space-y-3 text-sm" noValidate onSubmit={submit}>
          <div className="flex flex-col gap-1">
            <label htmlFor={inputId} className="text-pearl-200">
              {t`Name`}
            </label>
            <input
              id={inputId}
              className={controlClass}
              type="text"
              dir="auto"
              autoComplete="off"
              value={value}
              disabled={save.isPending}
              aria-invalid={tooLong || undefined}
              aria-describedby={tooLong ? `${inputId}-error` : undefined}
              onChange={(event) => setDraft(event.target.value)}
            />
            {tooLong && (
              <p id={`${inputId}-error`} className="text-crimson-200">
                {t`Use at most ${SERVER_NAME_MAX_LENGTH} characters.`}
              </p>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-3">
            <button
              type="submit"
              disabled={save.isPending || draft === null || tooLong}
              className="min-h-[44px] rounded-md border border-noir-600 px-3 text-pearl-200 hover:bg-noir-800 disabled:opacity-45"
            >
              {t`Save`}
            </button>
            {save.isSuccess && draft === null && <p role="status">{t`Saved`}</p>}
            {save.isError && (
              <p role="alert" className="text-crimson-200">
                {t`Could not save the server name. Use one line without control characters.`}
              </p>
            )}
          </div>
        </form>
      )}
    </section>
  );
}
