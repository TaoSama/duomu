/* Duomu's browser UI, composed of classic scripts. */
const duomuApp = (() => {
  "use strict";
  const state = Object.create(null);
  const modules = [];
  return {
    // Each classic script registers a suspended initializer. Its first yield
    // publishes live bindings without running its original statements.
    register(init) { modules.push(init(state)); },
    start() {
      // Copy descriptors without reading the values. A function can be called
      // before its module starts, while let and const keep their normal TDZ.
      for (const module of modules) {
        const { value: bindings } = module.next();
        if (bindings) Object.defineProperties(state, Object.getOwnPropertyDescriptors(bindings));
      }
      // Resume in page script order. Each module initializes synchronously.
      for (const module of modules) module.next();
      modules.length = 0;
    },
  };
})();
