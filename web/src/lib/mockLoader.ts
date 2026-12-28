/**
 * The demo's fixtures (lib/mock.ts and its siblings) load only in demo mode:
 * the production bundle carries them as a separate chunk, and a
 * panel talking to a real server never downloads it. main.tsx loads the chunk
 * before the first render in demo mode, so the synchronous helpers below can
 * read it.
 */

type MockModule = typeof import("./mock");

let loaded: MockModule | null = null;
let loading: Promise<MockModule> | null = null;

/** Load the demo's fixtures once; later calls share the first load. */
export function loadMock(): Promise<MockModule> {
  if (loaded) return Promise.resolve(loaded);
  loading ??= import("./mock").then((module) => {
    loaded = module;
    return module;
  });
  return loading;
}

/** The fixtures when they have loaded, else null. */
export function loadedMock(): MockModule | null {
  return loaded;
}
