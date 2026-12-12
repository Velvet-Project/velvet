import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

// jsdom has no layout, so this pins the overrides that keep Vidstack's menu switches and
// submenu chevrons right in RTL.
describe('RTL player menu styles', () => {
  const styles = readFileSync('src/components/playerDirection.css', 'utf8').replace(/\s+/g, ' ');

  it('anchors the switch handle at the inline start and mirrors its travel', () => {
    expect(styles).toContain('.vds-menu-checkbox::after { inset-inline-start: 0; }');
    expect(styles).toContain(
      "[dir='rtl'] .vds-menu-checkbox[aria-checked='true']::after { transform: translateX( calc(-1 * (var(--checkbox-width) - var(--checkbox-diameter) - var(--checkbox-gap))) ); }"
    );
  });

  it('mirrors the submenu chevrons', () => {
    expect(styles).toContain(
      "[dir='rtl'] :is(.vds-menu-open-icon, .vds-menu-close-icon) { transform: scaleX(-1); }"
    );
  });
});
