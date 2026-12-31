/** Where a tour's light and its card go (components/TourSpotlight.tsx). */

export interface Box {
  x: number;
  y: number;
  width: number;
  height: number;
}

export interface Size {
  width: number;
  height: number;
}

/** Between the light, the card and the edge of the window. */
export const GAP = 14;
/** Room left around the area itself. */
export const PAD = 8;

const clamp = (value: number, low: number, high: number) => Math.max(low, Math.min(value, Math.max(low, high)));

/** The part of an area to light: a little wider than it, inside the window. */
export function litBox(area: Box, view: Size): Box {
  const x = clamp(area.x - PAD, 4, view.width - 4);
  const y = clamp(area.y - PAD, 4, view.height - 4);
  return {
    x,
    y,
    width: clamp(area.x + area.width + PAD, x, view.width - 4) - x,
    height: clamp(area.y + area.height + PAD, y, view.height - 4) - y,
  };
}

/**
 * Puts the card beside the light: under it, above it, then to its right or
 * left. An area that leaves no room on any side is lit from its top down to
 * where the card starts. Without a light the card is in the middle. `left` is
 * what the card stays clear of at the left, the rail.
 */
export function placeCard(light: Box | null, card: Size, view: Size, left = 0): { light: Box | null; x: number; y: number } {
  const minX = left + GAP;
  const maxX = view.width - card.width - GAP;
  const maxY = view.height - card.height - GAP;
  if (!light) {
    return { light, x: clamp((view.width - card.width) / 2, GAP, maxX), y: clamp((view.height - card.height) / 2, GAP, maxY) };
  }
  const x = clamp(light.x + (light.width - card.width) / 2, minX, maxX);
  const y = clamp(light.y + (light.height - card.height) / 2, GAP, maxY);
  const below = light.y + light.height + GAP;
  if (below <= maxY) return { light, x, y: below };
  const above = light.y - GAP - card.height;
  if (above >= GAP) return { light, x, y: above };
  const right = light.x + light.width + GAP;
  if (right <= maxX) return { light, x: right, y };
  const before = light.x - GAP - card.width;
  if (before >= minX) return { light, x: before, y };
  const height = Math.max(0, maxY - GAP - light.y);
  return { light: { ...light, height }, x, y: clamp(maxY, GAP, maxY) };
}
