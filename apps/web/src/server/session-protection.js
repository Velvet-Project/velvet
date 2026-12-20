import { createCipheriv, createDecipheriv, createHmac, randomBytes } from 'node:crypto';

// Keep the generation visible to the atomic Valkey compare-and-set. Bind it
// and the exact session key to the ciphertext so moving a record fails closed.
export function sessionProtection(encodedKey) {
  const key = Buffer.from(encodedKey ?? '', 'base64');
  if (key.length !== 32 || key.toString('base64') !== encodedKey)
    throw new Error('USER_DATA_ENCRYPTION_KEY must encode 32 random bytes in base64');
  const aad = (id, generation) =>
    Buffer.from(JSON.stringify(['velvet-session-v1', id, generation]));
  return {
    // A changed key starts a fresh namespace. Expiring records under the old
    // key cannot block new logins or back-channel logout after rotation.
    prefix:
      'sess:v2:' +
      createHmac('sha256', key).update('velvet/session/namespace').digest('hex').slice(0, 24) +
      ':',
    seal(id, session) {
      const { _sessionGeneration: generation, ...payload } = session;
      // UserInfo can include unrelated addresses, groups, and other private
      // fields. Retain only the claims used by the UI and role re-check.
      if (payload.user?.profile) {
        const { sub, roles, realm_access, scope, scp, permissions, authorities } =
          payload.user.profile;
        payload.user = {
          ...payload.user,
          profile: {
            sub,
            roles,
            realm_access: realm_access && { roles: realm_access.roles },
            scope,
            scp,
            permissions,
            authorities,
          },
        };
      }
      const iv = randomBytes(12);
      const cipher = createCipheriv('aes-256-gcm', key, iv);
      cipher.setAAD(aad(id, generation));
      const data = Buffer.concat([
        iv,
        cipher.update(JSON.stringify(payload), 'utf8'),
        cipher.final(),
        cipher.getAuthTag(),
      ]);
      return { _sessionGeneration: generation, sealed: data.toString('base64') };
    },
    open(id, record) {
      const { _sessionGeneration: generation, sealed } = record;
      if (typeof generation !== 'string' || typeof sealed !== 'string')
        throw new Error('Invalid encrypted session');
      const data = Buffer.from(sealed, 'base64');
      if (data.length < 28) throw new Error('Invalid encrypted session');
      const cipher = createDecipheriv('aes-256-gcm', key, data.subarray(0, 12));
      cipher.setAAD(aad(id, generation));
      cipher.setAuthTag(data.subarray(-16));
      const clear = Buffer.concat([cipher.update(data.subarray(12, -16)), cipher.final()]);
      return { ...JSON.parse(clear.toString('utf8')), _sessionGeneration: generation };
    },
  };
}
