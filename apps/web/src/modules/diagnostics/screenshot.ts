/**
 * The app's own view, rendered in the page: no screen-share prompt and no system
 * screenshot, so it works while discreet mode is on. The DOM is cloned with its same-origin styles
 * into an SVG foreignObject and drawn on a canvas. Video, canvas and frames come out black; images
 * from other origins come out gray. Dialogs portaled outside the app root (the report sheet
 * itself) are never in it, and anything marked data-diagnostics-exclude is left out.
 *
 * Some browsers refuse to read back a canvas that drew such an SVG; then there is no screenshot and
 * the sheet says so. Nothing here leaves the page; Send does that, if the person chooses.
 */

const MAX_LONG_EDGE = 2560;
const MAX_INLINED_IMAGES = 150;
const IMAGE_TIMEOUT_MS = 5_000;
const JPEG_ABOVE_BYTES = 2 << 20;
const BLANK_PIXEL =
  'data:image/gif;base64,R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7';

export type ScreenshotResult =
  { status: 'captured'; blob: Blob; width: number; height: number } | { status: 'unsupported' };

function sameOrigin(url: string): boolean {
  try {
    const parsed = new URL(url, window.location.href);
    return (
      parsed.origin === window.location.origin ||
      parsed.protocol === 'data:' ||
      parsed.protocol === 'blob:'
    );
  } catch {
    return false;
  }
}

function inlineImage(source: HTMLImageElement): string | null {
  if (
    !source.complete ||
    source.naturalWidth === 0 ||
    !sameOrigin(source.currentSrc || source.src)
  ) {
    return null;
  }
  try {
    const canvas = document.createElement('canvas');
    const scale = Math.min(1, 640 / Math.max(source.naturalWidth, source.naturalHeight));
    canvas.width = Math.max(1, Math.round(source.naturalWidth * scale));
    canvas.height = Math.max(1, Math.round(source.naturalHeight * scale));
    canvas.getContext('2d')?.drawImage(source, 0, 0, canvas.width, canvas.height);
    return canvas.toDataURL('image/jpeg', 0.8);
  } catch {
    return null;
  }
}

function blackBox(original: Element, colour: string): HTMLElement {
  const box = document.createElement('div');
  const rect = original.getBoundingClientRect();
  const computed = window.getComputedStyle(original);
  box.style.cssText = `display:${computed.display === 'inline' ? 'inline-block' : computed.display};width:${rect.width}px;height:${rect.height}px;background:${colour};position:${computed.position};inset:${computed.inset};`;
  return box;
}

function inViewport(element: Element): boolean {
  const rect = element.getBoundingClientRect();
  return (
    rect.bottom > 0 &&
    rect.right > 0 &&
    rect.top < window.innerHeight &&
    rect.left < window.innerWidth
  );
}

/**
 * Clones root for rendering: media surfaces black, foreign images gray, excluded nodes and scripts
 * gone, form values and scroll offsets carried over. Exported for tests.
 */
export function prepareClone(root: Element): HTMLElement {
  const clone = root.cloneNode(true) as HTMLElement;
  let inlined = 0;
  const walk = (original: Element, copy: Element) => {
    const originals = Array.from(original.children);
    const copies = Array.from(copy.children);
    originals.forEach((child, index) => {
      const copied = copies[index];
      if (!copied) return;
      const tag = child.tagName.toLowerCase();
      if (
        child.hasAttribute('data-diagnostics-exclude') ||
        tag === 'script' ||
        tag === 'noscript' ||
        tag === 'template'
      ) {
        copied.remove();
        return;
      }
      if (
        tag === 'video' ||
        tag === 'canvas' ||
        tag === 'iframe' ||
        tag === 'object' ||
        tag === 'embed'
      ) {
        copied.replaceWith(blackBox(child, '#000'));
        return;
      }
      if (tag === 'img') {
        const image = child as HTMLImageElement;
        const data = inlined < MAX_INLINED_IMAGES && inViewport(image) ? inlineImage(image) : null;
        if (data) inlined++;
        (copied as HTMLImageElement).src = data ?? BLANK_PIXEL;
        copied.removeAttribute('srcset');
        if (!data) (copied as HTMLElement).style.background = '#2a2a2e';
      }
      if (tag === 'input' || tag === 'textarea') {
        const field = child as HTMLInputElement;
        const value = field.type === 'password' ? '••••••' : field.value;
        if (tag === 'textarea') copied.textContent = value;
        else copied.setAttribute('value', value);
      }
      if (child.scrollTop > 0 || child.scrollLeft !== 0) {
        (copied as HTMLElement).style.overflow = 'hidden';
        const shift = document.createElement('div');
        shift.style.transform = `translate(${-child.scrollLeft}px, ${-child.scrollTop}px)`;
        while (copied.firstChild) shift.appendChild(copied.firstChild);
        copied.appendChild(shift);
        walk(child, shift);
        return;
      }
      walk(child, copied);
    });
  };
  walk(root, clone);
  return clone;
}

function sameOriginCss(): string {
  const parts: string[] = [];
  for (const sheet of Array.from(document.styleSheets)) {
    try {
      for (const rule of Array.from(sheet.cssRules)) {
        // Fonts and images from a stylesheet would be fetched by the SVG; it cannot, so leave them.
        if (rule.cssText.startsWith('@font-face')) continue;
        parts.push(rule.cssText);
      }
    } catch {
      // A cross-origin stylesheet cannot be read; its rules are left out.
    }
  }
  return parts.join('\n').replace(/url\((?!["']?data:)[^)]*\)/g, 'none');
}

function loadImage(url: string): Promise<HTMLImageElement> {
  return new Promise((resolve, reject) => {
    const image = new Image();
    const timer = setTimeout(
      () => reject(new Error('screenshot render timed out')),
      IMAGE_TIMEOUT_MS
    );
    image.onload = () => {
      clearTimeout(timer);
      resolve(image);
    };
    image.onerror = () => {
      clearTimeout(timer);
      reject(new Error('screenshot render failed'));
    };
    image.src = url;
  });
}

const toBlob = (canvas: HTMLCanvasElement, type: string, quality?: number) =>
  new Promise<Blob | null>((resolve) => canvas.toBlob(resolve, type, quality));

/** Renders the app root as it is on screen now. */
export async function capturePageScreenshot(): Promise<ScreenshotResult> {
  try {
    const root = document.getElementById('root') ?? document.body;
    const width = window.innerWidth;
    const height = window.innerHeight;
    const frame = document.createElement('div');
    frame.className = document.body.className;
    const bodyStyle = window.getComputedStyle(document.body);
    frame.style.cssText = `width:${width}px;height:${height}px;overflow:hidden;background:${bodyStyle.backgroundColor};color:${bodyStyle.color};font-family:${bodyStyle.fontFamily};`;
    const style = document.createElement('style');
    style.textContent = sameOriginCss();
    frame.appendChild(style);
    frame.appendChild(prepareClone(root));
    const markup = new XMLSerializer().serializeToString(frame);
    const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}"><foreignObject x="0" y="0" width="100%" height="100%">${markup}</foreignObject></svg>`;
    const image = await loadImage(`data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`);
    const scale = Math.min(window.devicePixelRatio || 1, MAX_LONG_EDGE / Math.max(width, height));
    const canvas = document.createElement('canvas');
    canvas.width = Math.max(1, Math.round(width * scale));
    canvas.height = Math.max(1, Math.round(height * scale));
    const context = canvas.getContext('2d');
    if (!context) return { status: 'unsupported' };
    context.fillStyle = bodyStyle.backgroundColor || '#000';
    context.fillRect(0, 0, canvas.width, canvas.height);
    context.drawImage(image, 0, 0, canvas.width, canvas.height);
    let blob = await toBlob(canvas, 'image/png');
    if (blob && blob.size > JPEG_ABOVE_BYTES) blob = await toBlob(canvas, 'image/jpeg', 0.85);
    if (!blob) return { status: 'unsupported' };
    return { status: 'captured', blob, width: canvas.width, height: canvas.height };
  } catch {
    // A browser that taints the canvas (or cannot render the SVG) gives no screenshot.
    return { status: 'unsupported' };
  }
}
