// The shell must retire a loaded player synchronously on account change and
// pagehide. Importing the full session manager here would load it on every
// page. Before that module has run there are no leases to retire.
let retire: (() => void) | undefined;

export function registerPlaybackCleanup(cleanup: () => void) {
  retire = cleanup;
}

export function clearPlaybackSessions() {
  retire?.();
}
