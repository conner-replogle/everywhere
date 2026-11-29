import { expect, test } from "bun:test";
import { parseScratchSearch, scratchStart, startOnce } from "../src/lib/scratch-link";

test("a bare link starts a claude thread with no prompt", () => {
  expect(scratchStart(parseScratchSearch({}))).toEqual({ kind: "claude" });
});

test("kind and prompt come through, trimmed; a terminal takes no prompt", () => {
  expect(scratchStart(parseScratchSearch({ prompt: "  fix the wifi " }))).toEqual({ kind: "claude", prompt: "fix the wifi" });
  expect(scratchStart(parseScratchSearch({ kind: "terminal", prompt: "ls" }))).toEqual({ kind: "terminal" });
  expect(scratchStart(parseScratchSearch({ kind: "antigravity", prompt: "hi" }))).toEqual({ kind: "antigravity", prompt: "hi" });
});

test("odd params are dropped", () => {
  expect(parseScratchSearch({ kind: "Bad Kind!", prompt: "   " })).toEqual({});
  expect(parseScratchSearch({ kind: 3, prompt: ["x"] })).toEqual({});
  expect(parseScratchSearch({ prompt: 42 })).toEqual({ prompt: "42" });
});

test("startOnce starts once per key and allows a retry after failure", async () => {
  let n = 0;
  const start = () => Promise.resolve(++n);
  const [a, b] = await Promise.all([startOnce("k1", start), startOnce("k1", start)]);
  expect([a, b, n]).toEqual([1, 1, 1]);
  expect(await startOnce("k2", start)).toBe(2);

  let fails = true;
  const flaky = () => (fails ? Promise.reject(new Error("offline")) : Promise.resolve("ok"));
  await expect(startOnce("k3", flaky)).rejects.toThrow("offline");
  fails = false;
  expect(await startOnce("k3", flaky)).toBe("ok");
});
