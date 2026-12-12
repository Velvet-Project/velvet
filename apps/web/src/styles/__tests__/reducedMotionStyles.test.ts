import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

// jsdom has no layout or animation engine, so this pins the reduced-motion rules.
describe('Reduce motion styles', () => {
  const styles = readFileSync('src/index.css', 'utf8').replace(/\s+/g, ' ');
  const block = (selector: string) => {
    const start = styles.indexOf(`${selector} {`);
    expect(start, `rule for ${selector}`).toBeGreaterThanOrEqual(0);
    return styles.slice(start, styles.indexOf('}', start));
  };

  it('runs animations instantly and once instead of removing them, so fill modes keep end states', () => {
    const rule = block(":root[data-motion='reduce'] *::backdrop");
    expect(rule).toContain('animation-duration: 0.01ms !important');
    expect(rule).toContain('animation-iteration-count: 1 !important');
    expect(rule).toContain('transition-duration: 0.01ms !important');
    expect(rule).not.toMatch(/animation: none/);
  });

  it('keeps spinners and the player buffering ring turning', () => {
    const rule = block(
      ":root[data-motion='reduce'] [data-buffering] :is(.vds-buffering-icon, .vds-buffering-spinner)"
    );
    expect(rule).toContain('animation-iteration-count: infinite !important');
    expect(styles).toContain(":root[data-motion='reduce'] .animate-spin,");
  });

  it('does not animate card titles', () => {
    expect(styles).not.toContain('scene-card-marquee');
  });
});
