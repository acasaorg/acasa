import { describe, expect, it } from "vitest";

import { categoryTextId, releaseUrl } from "./shared";

describe("app store helpers", () => {
  it("builds safe GitHub release links only for https URLs", () => {
    expect(releaseUrl("https://github.com/jellyfin/jellyfin/", "v10.10.7")).toBe(
      "https://github.com/jellyfin/jellyfin/releases/tag/v10.10.7",
    );
    expect(releaseUrl("javascript:alert(1)", "v1")).toBeUndefined();
    expect(releaseUrl("https://github.com/jellyfin/jellyfin", "")).toBeUndefined();
  });

  it("maps known categories with a safe fallback", () => {
    expect(categoryTextId("ai")).toBe("storeCategoryAi");
    expect(categoryTextId("monitoring")).toBe("storeCategoryMonitoring");
    expect(categoryTextId("unknown-cat")).toBe("storeCategoryTools");
  });
});
