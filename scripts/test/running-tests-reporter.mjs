// A node:test reporter that writes the state of the run whenever it changes, one JSON
// object per line: the tests running right now and why others have failed. The usual
// reporters print both only at the end, which a run that hangs never reaches.
const why = (error) => String(error?.cause?.stack ?? error?.cause ?? error?.message ?? error);

export default async function* running(events) {
  const tests = [], failed = [];
  for await (const { type, data } of events) {
    if (type !== "test:dequeue" && type !== "test:complete") continue;
    const id = `${data.nesting} ${data.line}:${data.column} ${data.name}`;
    if (type === "test:dequeue") tests.push({ id, name: data.name });
    else {
      const at = tests.findIndex((test) => test.id === id);
      if (at >= 0) tests.splice(at, 1);
      const { passed, error } = data.details ?? {};
      if (passed === false && error?.failureType !== "subtestsFailed") failed.push(`${data.name}: ${why(error)}`);
    }
    yield `${JSON.stringify({ running: tests.map((test) => test.name), failed })}\n`;
  }
}
