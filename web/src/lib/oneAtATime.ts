/**
 * Runs one send at a time and drops calls made meanwhile, so a double click
 * on an answer button sends it once. The flag is held here, not in React
 * state: a second click can arrive before the page has rendered again.
 */
export function oneAtATime(onBusy: (busy: boolean) => void): (run: () => Promise<unknown>) => void {
  let busy = false;
  return (run) => {
    if (busy) return;
    busy = true;
    onBusy(true);
    void run().finally(() => {
      busy = false;
      onBusy(false);
    });
  };
}
