import assert from "node:assert/strict";

/*
 * Asserts that a parser stays linear, whatever else the machine is doing: it
 * compares the cost of an input with that of one four times as long, never
 * with a fixed time. Linear work grows about 4 times, quadratic about 16.
 *
 * It counts this process's CPU time, which waiting for a busy core does not
 * add to, and keeps the lowest of several rounds, which drops compilation,
 * garbage collection and cache misses.
 */

const SIZE = 5_000;
const GROWTH = 4;
/** Halfway, by ratio, between linear (4) and quadratic (16). */
const MAX_RATIO = 8;
/** What a parse too short to measure may add; a quadratic one takes far longer at these sizes. */
const SLACK_MS = 1;
const MIN_ROUNDS = 5;
const MAX_ROUNDS = 10;
/** A linear parse stays far below this over all rounds; more rounds of a slow one prove nothing. */
const MAX_CPU_MS = 2_000;

function cpuMs(run) {
  const before = process.cpuUsage();
  run();
  const { user, system } = process.cpuUsage(before);
  return (user + system) / 1000;
}

/**
 * input(n) builds a text whose hostile part is about n characters long. cost
 * runs its argument and returns what that took; only this check's own test
 * replaces it.
 */
export function assertLinear(parse, input, cost = cpuMs) {
  const short = input(SIZE);
  const long = input(SIZE * GROWTH);
  parse(short); // The first run mostly measures compilation.
  let shortMs = Infinity;
  let longMs = Infinity;
  let spent = 0;
  for (let round = 1; round <= MAX_ROUNDS && spent < MAX_CPU_MS; round++) {
    const shortRun = cost(() => parse(short));
    const longRun = cost(() => parse(long));
    spent += shortRun + longRun;
    shortMs = Math.min(shortMs, shortRun);
    longMs = Math.min(longMs, longRun);
    if (round >= MIN_ROUNDS && longMs <= shortMs * MAX_RATIO + SLACK_MS) return;
  }
  assert.fail(`not linear: ${GROWTH} times the input took ${longMs.toFixed(2)} ms of CPU time against ${shortMs.toFixed(2)} ms`);
}
