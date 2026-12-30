// node:vm for page scripts: every context also gets the main chat's address
// (web/main-route.js), which index.html loads before all other scripts.
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("../../web/main-route.js", import.meta.url), "utf8");
const page = { location: { hash: "" }, history: { state: null }, addEventListener() {} };
vm.runInNewContext(source, page);
export const duomuMainRoute = page.duomuMainRoute;

const withRoute = (context = {}) => {
  if (!vm.isContext(context) && !("duomuMainRoute" in context)) context.duomuMainRoute = duomuMainRoute;
  return context;
};
export default {
  ...vm,
  createContext: (context, ...rest) => vm.createContext(withRoute(context), ...rest),
  runInNewContext: (code, context, ...rest) => vm.runInNewContext(code, withRoute(context), ...rest),
};
