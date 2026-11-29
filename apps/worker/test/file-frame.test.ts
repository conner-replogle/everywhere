import { describe, expect, test } from "bun:test";
import { fileFrameCSP } from "../src/file-frame";

describe("fileFrameCSP", () => {
  const csp = fileFrameCSP("https://ai.replogle.dev");
  test("only the app frames it, and never 'self'", () => {
    expect(csp).toContain("frame-ancestors https://ai.replogle.dev");
    expect(csp).not.toContain("'self'");
  });
  test("the page's own scripts run, but it can't call out or post forms", () => {
    expect(csp).toContain("script-src 'unsafe-inline'");
    expect(csp).toContain("connect-src 'none'");
    expect(csp).toContain("form-action 'none'");
    expect(csp).toContain("default-src 'none'");
  });
});
