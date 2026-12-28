/**
 * Bounds the built-in terminal host accepts for a pane's size
 * (termhost.MinRows..MaxRows, MinCols..MaxCols). Kept out of api.ts so the
 * mock can use them without a runtime import cycle.
 */
export const TERMINAL_SIZE_BOUNDS = { minRows: 10, maxRows: 500, minCols: 40, maxCols: 1000 } as const;
