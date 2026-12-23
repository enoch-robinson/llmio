// Node-only suites should not load React, jest-dom or the theme harness.
if (typeof document !== "undefined") await import("./dom-setup")
export {}
