/**
 * A random version 4 UUID from crypto.getRandomValues, which every page has. Browsers offer
 * crypto.randomUUID only over HTTPS or on the same machine.
 */
export { offlineOperationID as randomUUID } from '../platform/velvet/offline/scope';
