import { expect, test } from "bun:test";
import { canPreview, localFilePath, previewKind } from "../src/lib/file-links";

const CWD = "/home/me/proj";
const HOME = "/home/me";

test("absolute, relative, ~ and file:// links name device files", () => {
  expect(localFilePath("/home/me/out/demo.mp4", CWD)).toBe("/home/me/out/demo.mp4");
  expect(localFilePath("docs/report.html", CWD)).toBe("/home/me/proj/docs/report.html");
  expect(localFilePath("./a/../b/c.md", CWD)).toBe("/home/me/proj/b/c.md");
  expect(localFilePath("../x.txt", CWD)).toBe("/home/me/x.txt");
  expect(localFilePath("~/Videos/a.webm", CWD, HOME)).toBe("/home/me/Videos/a.webm");
  expect(localFilePath("file:///tmp/my%20page.html")).toBe("/tmp/my page.html");
  expect(localFilePath("/tmp/my%20clip.mp4")).toBe("/tmp/my clip.mp4");
});

test("line anchors and suffixes are dropped", () => {
  expect(localFilePath("src/main.ts#L12", CWD)).toBe("/home/me/proj/src/main.ts");
  expect(localFilePath("/home/me/proj/src/main.ts:12:4")).toBe("/home/me/proj/src/main.ts");
});

test("web links, anchors and the app's pages aren't files", () => {
  for (const href of ["https://example.com/a.html", "mailto:me@example.com", "#top", "//cdn.example.com/x.js", "/d/abc/t/def", "/settings"]) {
    expect(localFilePath(href, CWD)).toBeNull();
  }
  // Relative without a folder to start from, or ~ without home.
  expect(localFilePath("a.txt")).toBeNull();
  expect(localFilePath("~/a.txt", CWD)).toBeNull();
});

test("kinds by name", () => {
  expect(previewKind("/x/a.MP4").kind).toBe("video");
  expect(previewKind("/x/a.html")).toEqual({ kind: "html", mediaType: "text/html" });
  expect(previewKind("/x/a.mp3").kind).toBe("audio");
  expect(previewKind("/x/Makefile").kind).toBe("other");
  expect(canPreview("notes.txt")).toBe(true);
  expect(canPreview("archive.zip")).toBe(false);
});
