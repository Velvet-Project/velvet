# Personal sync and recovery

## Who can do what

The identity provider manages OIDC accounts. Velvet uses the verified issuer and subject. Changing
a username, display name or email leaves the account intact. Changing the issuer or subject creates
a different account. Keep that pair stable across clients and any future Go authentication service.
The account pin checks that the browser is still using the account shown when a change was requested.
It grants no access by itself.

1. The operator provisions a Core key. The administrator enables User Data, selects server storage
   and accepts the warning. Existing server grants require a fresh review under **Data storage**.
   The Plugins page reports a missing review or unavailable storage. Check Core's startup
   log for the reason if storage is unavailable, including a key that was never set.
2. Each person opts in under **Settings → Privacy → Sync across devices**. Sign in with the same
   account on another browser to use that choice. No pairing code or second password is required.
3. **Turn off sync** stops further synchronization for this account across devices. **Erase server
   data** also removes the plugin's personal records after confirmation. Local copies, other
   operational records and past backups have separate lifetimes. Stopping sync does not download
   a local copy. Re-enabling sync can reveal retained records. While the server offers sync,
   you can erase the whole server copy even after opting out. Clearing individual categories
   requires active sync.

Revoking server storage or uninstalling the plugin clears previous opt-ins. Disabling
server storage, removing the plugin or losing the key makes individual erasure unavailable.
An administrator can restore availability with the operator's help or delete the entire
plugin namespace. Temporary plugin disablement keeps the grant and existing choices.

Administrators can control the plugin and uninstall it, including deleting its storage. Their role
gives them no other person's sync controls or records. A signed plugin package establishes its
publisher and integrity. The plugin still processes readable data inside its sandbox. Trust the
operator and the software served to the browser. This is server-side encryption. A host operator
who can change the running software, read memory or obtain the keys and files can read the data.

## Upgrade

1. Stop writers. Take an encrypted backup and a protected, consistent pre-upgrade snapshot of the
   database and complete extension root, including hidden files. Verify recovery in isolation.
   Older backups can omit sensitive plugins. Keep keys separate from the archives.
2. Provision an independent random 32-byte base64 `VELVET_USER_DATA_KEY`. Compose's
   `scripts/generate-secrets.sh` fills missing values. Reuse existing keys when upgrading.
   Preserve the backup key and Web session key separately. Use a secret manager where available.
3. Start one upgraded Core against the extension root. Core preserves the random pseudonym key
   in `.identity-key` and wraps a separate random seed in `.user-data-storage-key` under the
   extension root. Keep both files with the installation. Core seals old records one file at
   a time and authenticates each replacement. Leave room for temporary files and 32 bytes of
   overhead per encrypted document under the storage quota. An interrupted migration can be
   restarted with the same key. After migration a plaintext replacement fails validation.
   Startup recovers the last publication and removes abandoned invocation workspaces before
   checking stored records.
   Missing provisioning leaves an unconverted installation browser-only and old files readable.
   Missing or incorrect keys, a missing seed, or a failed record check disable server sync.
   The rest of Core can still start and other plugins keep their identities. Recover the
   matching seed and key before retrying. Never remove the migration marker.
   Upgrade Core before installing User Data 0.12.0. A compatibility adapter enforces the same
   account boundaries for existing 0.10.0 packages.
4. Upgrade all Web replicas together. Retire old sessions and sign in again. Review the hosting
   warning, then let users opt in. Confirm a synthetic account can resume on a second browser
   and cannot read another account's data. Older clients relying on public availability stay
   local or show sync unavailable.

**Rollback requires the matching pre-upgrade snapshot and binaries together.** Stop writers
first. Older Core versions expect plaintext and cannot read migrated records. The restored
snapshot will lack later changes.

Use a single writing Core per extension root, including during migration, backup and restore.
The workspace locks are process-local. Multiple Web gateways can share the same Valkey instance,
session signing secret and Web encryption key. Separate Core installations have distinct namespaces.
Sharing a key alone cannot synchronize them. Multiple concurrent Core writers would require
shared coordination, consistent record storage and a transactional consent check.

## Rotation and recovery

- With writers stopped, preserve an encrypted backup and its keys. Set the old wrapping key as
  `VELVET_USER_DATA_PREVIOUS_KEY` and a new random value as `VELVET_USER_DATA_KEY`. Start one Core.
  Core atomically rewraps the independent storage seed. Remove the previous value, restart and verify sync.
  This preserves the seed, records and consent. If an attacker already obtained the seed,
  rewrapping alone cannot revoke that access.
- Use `backup create <library-id> --encrypt` for all installations. Core requires it when an
  installed User Data plugin has files, including counters and records retained after switching
  to browser storage. Empty installations can still use ordinary backups. After uninstall with
  retained data, the namespace has no package and is omitted from installation backups.
  Reinstall before backing up or preserve a protected snapshot of the complete root. Use a
  dedicated, access-restricted encrypted volume for the backup root and temporary staging files.
  Retain the corresponding backup key and wrapping key version for each backup. Keep them apart
  from archive access. A new key cannot recover existing encrypted records. Restore an
  archive made before rotation into a fresh root with the key used when that archive was made.
- Restore into a fresh installation using the [operator CLI](deployment.md#installation-backup-and-restore).
  For migrated records, Core wraps the pseudonym key and storage seed together only inside
  the encrypted backup. Recovery needs both external keys. For a pre-upgrade backup, supply a
  new independent storage key on the target to encrypt the legacy records during restore.
  If interrupted after publishing a plugin, retry with the same archive and keys. Core
  compares authenticated document contents and preserves later clear generations.
  Restored packages await review and the archive carries no user consent. A backup can
  restore records erased after it was made. Limit retention.
- Rotating `VELVET_WEB_ENCRYPTION_KEY` starts a fresh session namespace. Old sessions expire under
  the previous namespace. Old Valkey persistence files, snapshots and backups may still contain
  readable pre-upgrade sessions. Apply the operator's retention and disposal policies.

### If the storage key or seed is lost

Core can run while server sync is disabled. Recover the original key and matching wrapped
seed, or restore a protected archive into a fresh installation with the keys for that archive.
While encrypted records are locked, Core cannot include them in a new installation backup
or a pre-restore recovery point. To back up the rest of the installation, uninstall User Data
with **retain data** and separately preserve the complete extension root, including hidden files.

**Starting over permanently discards every user's server copy.** Only after accepting that
loss, uninstall User Data with **delete data**. This also removes the wrapped seed. If the
plugin was already uninstalled with retained data, reinstall it before deleting its data.
Provision a fresh independent `VELVET_USER_DATA_KEY`, restart Core, reinstall the plugin
and review server storage again. Each user must opt in again. Older backups remain subject
to their own retention and key requirements.

## Storage boundaries

Core uses a plugin-specific HMAC pseudonym and keeps consent outside the guest workspace. Core
checks consent while holding the same lock used to publish writes. The internal legacy handoff
can move existing server records, and recovery can advance clear generations independently.
Personal documents use AES-256-GCM with a fresh random nonce and the logical file path bound to
the ciphertext. Core derives keys per document, scoped to this plugin. A worker gets only the
keys it needs for the current call. The guest receives document contents without the keys.
The release scheduler gets opted-in follow lists and its cursor. Restore can enumerate pseudonyms
and update counters. Directory migrations have no document access. File names, sizes, times, clear counters and restore tombstones remain
visible. Timing and repeated pseudonyms can still link activity. Anyone who obtains the
shared installation identity key and knows an issuer and subject can derive the corresponding
pseudonym. Keep that key out of general-purpose file shares, support bundles and logs.

Preparing a scene for playback leaves a row with the scene, a hash of the account and the start
position for about six hours. While Personalization is on, the player also keeps its last position in
that row; turning it off leaves the last one there. Opening a scene can queue a metadata lookup at a
provider.

PostgreSQL can contain authorization and playback records, device ownership and legacy rows
pending handoff. The sync key covers plugin documents only. Restrict access to PostgreSQL,
logs, proxies and snapshots. Web encrypts session contents using its own key. Session IDs,
generation markers and expiration metadata remain visible to the session store.
