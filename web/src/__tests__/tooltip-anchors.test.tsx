import { readFileSync, readdirSync, statSync } from "fs";
import { join } from "path";

// react-tooltip v6 resolves data-tooltip-id anchors strictly against mounted
// <Tooltip id=...> instances (no v4 fallback), so an anchor whose id has no
// mount anywhere in the app silently loses its tooltip. The mounts live in
// index.tsx at the app root (outside Routes), which this test locks in for
// every static anchor id under web/src. Dynamic (template-literal) anchor ids
// cannot be resolved statically and are skipped; they preserved their
// pre-existing v4 behavior in this migration.

const SRC_ROOT = join(process.cwd(), "src");
const SOURCE_EXTENSIONS = [".ts", ".tsx", ".js", ".jsx"];

function collectSourceFiles(dir: string): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(dir)) {
    if (entry === "__tests__" || entry.startsWith(".")) {
      continue;
    }
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) {
      files.push(...collectSourceFiles(full));
      continue;
    }
    if (/\.(test|spec)\./.test(entry)) {
      continue;
    }
    const dot = entry.lastIndexOf(".");
    if (dot !== -1 && SOURCE_EXTENSIONS.includes(entry.slice(dot))) {
      files.push(full);
    }
  }
  return files;
}

describe("react-tooltip anchor ids resolve to mounted Tooltips", () => {
  it("every static data-tooltip-id has a matching <Tooltip id=...> mount", () => {
    const files = collectSourceFiles(SRC_ROOT);
    expect(files.length).toBeGreaterThan(0);

    const anchorPattern = /data-tooltip-id="([^"]+)"/g;
    const mountPattern = /<Tooltip\b[^>]*?id="([^"]+)"/g;

    const anchorIds = new Set<string>();
    const mountIds = new Set<string>();

    for (const file of files) {
      const content = readFileSync(file, "utf8");
      for (const match of Array.from(content.matchAll(anchorPattern))) {
        anchorIds.add(match[1]);
      }
      for (const match of Array.from(content.matchAll(mountPattern))) {
        mountIds.add(match[1]);
      }
    }

    // sanity: the scan must see the known anchors and the root-level mounts
    expect(anchorIds.size).toBeGreaterThan(0);
    for (const id of ["replicated-tooltip", "disable-deployment-tooltip"]) {
      expect(anchorIds.has(id)).toBe(true);
      expect(mountIds.has(id)).toBe(true);
    }

    const orphaned = Array.from(anchorIds).filter((id) => !mountIds.has(id));
    expect(orphaned).toEqual([]);
  });
});
