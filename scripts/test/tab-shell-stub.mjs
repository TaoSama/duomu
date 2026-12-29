// Stands in for web/app-tab-shell.js where a test runs a slice of the app:
// nothing is ever parked, so every tab takes its full open and close path.
export const tabShellStub = () => ({
  register() {}, reset() {}, drop() {}, markStale() {}, parkedStale() {}, changed() {},
  leave: () => false, enter: () => false, isActive: () => false, isParked: () => false,
  warm: async () => {}, afterPaint(fn) { fn(); }, tapOnLift: () => () => false,
});
