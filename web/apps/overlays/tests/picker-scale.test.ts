import { describe, expect, it } from 'vitest';
import { cssToLogicalScale, overlayRects } from '../src/geom';

describe('Windows picker and snap preview', () => {
  const css = { x: 440, y: 240, w: 400, h: 192 };
  const pixels = { x: 550, y: 300, w: 500, h: 240 };

  it('maps a drag to the physical crop when WebView2 is at 125% on a 100% display', () => {
    const picker = overlayRects('1', 1.25);
    expect(picker.toNative(css)).toEqual(pixels);
    expect(picker.fromNative(pixels)).toEqual(css);
  });

  it('does not double-scale when the display and the page are both at 125%', () => {
    const picker = overlayRects('1.25', 1.25);
    expect(picker.toNative(css)).toEqual(css);
    expect(picker.fromNative(css)).toEqual(css);
  });

  it.each([2, 2.5])('keeps the crop and the preview aligned on a 200%% display with page DPR %s', (dpr) => {
    const drag = { x: 550 / dpr, y: 300 / dpr, w: 500 / dpr, h: 240 / dpr };
    const logical = overlayRects('2', dpr).toNative(drag);
    expect(logical).toEqual({ x: 275, y: 150, w: 250, h: 120 });
    expect(overlayRects('2', dpr).fromNative(logical)).toEqual(drag);
  });

  it('maps the same native selection into a note with a different page scale', () => {
    const picker = overlayRects('1.5', 1.25);
    const note = overlayRects('1.5', 1);
    const preview = note.fromNative(picker.toNative(css))!;
    for (const k of ['x', 'y', 'w', 'h'] as const) expect(preview[k]).toBeCloseTo(pixels[k], 8);
  });

  it('leaves other platforms, browser previews and cancellation alone', () => {
    const picker = overlayRects(null, 2);
    expect(picker.toNative(css)).toEqual(css);
    expect(picker.fromNative(null)).toBeNull();
    expect(picker.toNative(null)).toBeNull();
  });

  it('maps native card hits to CSS pixels with 200% display and 125% text scaling', () => {
    const scale = cssToLogicalScale('2', 2.5);
    // The card starts at 39.6 CSS pixels and Copy spans [249.3, 303.6).
    expect(45 / scale).toBeLessThan(39.6);
    expect(346 / scale).toBeGreaterThan(249.3);
    expect(346 / scale).toBeLessThan(303.6);
    expect((86 + 34) * scale).toBe(150);
  });
});
