// The directory's A–Z letters and how the rail fits them.
export const DIRECTORY_LETTERS = ['#', ...'ABCDEFGHIJKLMNOPQRSTUVWXYZ'];

/** The smallest height a rail entry gets before the rail shows every other letter. */
const MINIMUM_SLOT_PX = 14;

export interface RailSlot {
  /** The letter shown. */
  label: string;
  /** The letters the slot stands for: itself, or itself and the hidden letter after it. */
  letters: string[];
  /** The letter a jump from this slot goes to: the first of its letters with entries. */
  target: string | null;
}

/**
 * The rail's entries for its height: every letter when each gets at least
 * MINIMUM_SLOT_PX, otherwise every other letter (as iOS does), each slot still reaching the
 * hidden letter after it. # always stands alone.
 */
export const railSlots = (
  height: number,
  available: Pick<ReadonlySet<string>, 'has'>
): RailSlot[] => {
  const collapse = height > 0 && height < DIRECTORY_LETTERS.length * MINIMUM_SLOT_PX;
  const alphabet = DIRECTORY_LETTERS.slice(1);
  const groups: string[][] = collapse
    ? alphabet.flatMap((letter, index) =>
        index % 2 === 0 ? [alphabet.slice(index, index + 2)] : []
      )
    : alphabet.map((letter) => [letter]);
  groups.unshift(['#']);
  return groups.map((letters) => ({
    label: letters[0],
    letters,
    target: letters.find((letter) => available.has(letter)) ?? null,
  }));
};

/** The letter with entries nearest the alphabet position `index`; the earlier wins a tie. */
export const nearestAvailableLetter = (
  index: number,
  available: Pick<ReadonlySet<string>, 'has'>
): string | null => {
  for (let distance = 0; distance < DIRECTORY_LETTERS.length; distance += 1) {
    for (const candidate of [index - distance, index + distance]) {
      const letter = DIRECTORY_LETTERS[candidate];
      if (letter && available.has(letter)) return letter;
    }
  }
  return null;
};
