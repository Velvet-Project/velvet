import { t } from '@lingui/core/macro';
import { useState } from 'react';
import type { RuntimeConfig } from '../../config/runtime';
import { resolveBranding } from '../../config/branding';

function verificationPage(config: RuntimeConfig) {
  if (!config.VELVET_DEVICE_VERIFICATION_URI || config.VITE_DISABLE_AUTH === 'true') return null;
  try {
    const url = new URL(config.VELVET_DEVICE_VERIFICATION_URI);
    if (
      url.protocol !== 'https:' ||
      url.origin !== new URL(config.VITE_OIDC_AUTHORITY).origin ||
      url.username ||
      url.password ||
      url.hash
    )
      return null;
    return url;
  } catch {
    return null;
  }
}

export default function ActivateTV({ config }: { config: RuntimeConfig }) {
  const { appName, logoUrl } = resolveBranding(config);
  const page = verificationPage(config);
  const parameter = config.VELVET_DEVICE_CODE_PARAMETER;
  const [code, setCode] = useState('');
  const button =
    'block w-full rounded-md bg-crimson-600 px-4 py-3 text-center text-sm font-medium text-white hover:bg-crimson-500 focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';
  return (
    <main className="sign-in-page">
      <section className="sign-in-panel space-y-5 p-6 text-sm leading-6 text-pearl-200 sm:p-8">
        <div className="flex items-center gap-3 font-display text-lg text-pearl-50">
          {logoUrl && <img alt="" src={logoUrl} className="h-8 max-w-32 object-contain" />}
          {appName}
        </div>
        <h1 className="font-display text-2xl font-semibold text-pearl-50">{t`Sign in on your TV`}</h1>
        {page ? (
          <>
            <p>{t`Only approve a request you started on your own TV. Check that the code matches before you approve.`}</p>
            <p className="break-words text-pearl-300">
              {t`Sign-in provider`} <bdi className="font-semibold">{page.host}</bdi>
            </p>
            {parameter && ['user_code', 'userCode', 'code'].includes(parameter) ? (
              <form
                autoComplete="off"
                className="space-y-4"
                onSubmit={(event) => {
                  event.preventDefault();
                  if (!code.trim()) return;
                  const target = new URL(page);
                  target.searchParams.set(parameter, code.trim());
                  window.location.assign(target.href);
                }}
              >
                <label className="block">
                  {t`Code shown on your TV`}
                  <input
                    className="mt-1 w-full rounded-md border border-noir-600 bg-noir-950 px-3 py-3 text-center font-mono text-xl tracking-wider text-pearl-50 focus-visible:ring-2 focus-visible:ring-crimson-400"
                    dir="ltr"
                    autoCapitalize="off"
                    spellCheck={false}
                    required
                    maxLength={128}
                    value={code}
                    onChange={(event) => setCode(event.target.value)}
                  />
                </label>
                <button
                  type="submit"
                  className={button}
                  disabled={!code.trim()}
                >{t`Continue to sign-in`}</button>
              </form>
            ) : (
              <>
                <p>{t`Enter the code from your TV on the next page.`}</p>
                <a className={button} href={page.href} rel="noreferrer">{t`Continue to sign-in`}</a>
              </>
            )}
          </>
        ) : (
          <p>{t`Scan the QR code on your TV or open the sign-in address shown beside it. Enter the code there to continue.`}</p>
        )}
      </section>
    </main>
  );
}
