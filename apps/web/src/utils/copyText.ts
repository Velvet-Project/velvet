/**
 * Copies a text, and rejects when the browser refuses. Browsers offer navigator.clipboard only over
 * HTTPS or on the same machine; elsewhere the older copy command still works from a click.
 */
export const copyText = async (text: string): Promise<void> => {
  if (navigator.clipboard) return navigator.clipboard.writeText(text);
  let copied = false;
  const answer = (event: ClipboardEvent) => {
    event.clipboardData?.setData('text/plain', text);
    event.preventDefault();
    copied = true;
  };
  document.addEventListener('copy', answer);
  // Its result is no use: WebKit returns false although it copies.
  document.execCommand('copy');
  document.removeEventListener('copy', answer);
  if (!copied) throw new Error('Copy refused');
};
