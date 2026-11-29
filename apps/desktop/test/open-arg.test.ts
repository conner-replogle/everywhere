import { expect, test } from "bun:test";
import { openPath } from "../src/open-arg";

const ORIGIN = "https://ai.example.dev";

test("a path or an app URL opens that page", () => {
  expect(openPath(["app", "--open=/d/dev1/scratch/new?kind=terminal"], ORIGIN)).toBe("/d/dev1/scratch/new?kind=terminal");
  expect(openPath(["--open=https://ai.example.dev/d/dev1#x"], ORIGIN)).toBe("/d/dev1#x");
});

test("nothing, or anywhere but the app, opens nothing", () => {
  expect(openPath(["app"], ORIGIN)).toBeNull();
  expect(openPath(["--open=https://evil.example.com/d/x"], ORIGIN)).toBeNull();
  expect(openPath(["--open=//evil.example.com/x"], ORIGIN)).toBeNull();
  expect(openPath(["--open=javascript:alert(1)"], ORIGIN)).toBeNull();
  expect(openPath(["--open=d/relative"], ORIGIN)).toBeNull();
});
