import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, resolve } from "node:path";

import { describe, expect, it } from "vitest";

const currentDir = dirname(fileURLToPath(import.meta.url));
const groupsViewSource = readFileSync(
  resolve(currentDir, "../GroupsView.vue"),
  "utf8",
);
const groupFormSource = readFileSync(
  resolve(currentDir, "../../../components/admin/group/GroupForm.vue"),
  "utf8",
);

describe("groups model allowlist layout", () => {
  it("keeps the toolbar outside of the scrolling list content", () => {
    expect(groupFormSource).toContain("overflow-hidden rounded-lg border");
    expect(groupFormSource).toContain("max-h-64 space-y-2 overflow-y-auto p-2");
    expect(groupFormSource).not.toContain("sticky top-0");
  });

  it("uses a wide dialog and keeps model pricing controls responsive", () => {
    expect(groupsViewSource).toContain('width="wide"');
    expect(groupFormSource).toContain(
      "btn btn-secondary shrink-0 whitespace-nowrap",
    );
  });
});
