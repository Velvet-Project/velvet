/** Letters a search needs before it is sent while the person types. One letter matches most of a library. */
export const SEARCH_TYPING_MIN_LENGTH = 2;

/** One character of these scripts can be a whole word. A single Korean letter (ㄱ) is not one yet. */
const WORD_CHARACTER = /^[\p{sc=Han}\p{sc=Hiragana}\p{sc=Katakana}\uac00-\ud7a3]/u;

/** Whether the search page sends `text` while it is typed. */
export const searchesWhileTyping = (text: string): boolean => {
  const letters = text.normalize('NFC'); // A letter and its accent can be stored as two.
  return Array.from(letters).length >= SEARCH_TYPING_MIN_LENGTH || WORD_CHARACTER.test(letters);
};
