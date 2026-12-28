// Resolves "./name" to "./name.ts", as the bundler does, so a test can import
// a lib that imports its neighbours. Import this first, then the lib with
// `await import(...)`: a static import resolves before this runs.

import { registerHooks } from "node:module";

registerHooks({
  resolve: (specifier, context, next) => next(/^\.\/\w+$/.test(specifier) ? `${specifier}.ts` : specifier, context),
});
