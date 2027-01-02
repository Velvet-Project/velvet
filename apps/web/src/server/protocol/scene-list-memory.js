/**
 * Where Core's scene lists go on, for players that ask by position while Core pages by cursor.
 *
 * Each catalog has its own, and so each Core credential; `list` names the entity, filter and order.
 * Bounded and short-lived, and without any person's data. Without an entry a list is walked from
 * its start, so losing one only costs requests.
 */
export function createListPositions({
  ttlMs = 5 * 60_000,
  maxLists = 50,
  maxPerList = 1_000,
  now = () => Date.now(),
} = {}) {
  const lists = new Map();
  return {
    /** The closest known `[position, place]` at or before `position`, or null. */
    nearest(list, position) {
      let best = null;
      for (const [known, { place, at }] of lists.get(list) || []) {
        if (known <= position && (!best || known > best[0]) && now() - at <= ttlMs) {
          best = [known, place];
        }
      }
      return best;
    },
    set(list, position, place) {
      const positions = lists.get(list) || new Map();
      // Re-inserted, so the list and position used longest ago go first.
      lists.delete(list);
      lists.set(list, positions);
      positions.delete(position);
      positions.set(position, { place, at: now() });
      if (positions.size > maxPerList) positions.delete(positions.keys().next().value);
      if (lists.size > maxLists) lists.delete(lists.keys().next().value);
    },
    forget(list) {
      lists.delete(list);
    },
  };
}
