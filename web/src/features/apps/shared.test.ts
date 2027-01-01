import { describe, expect, it } from "vitest";

import { categoryTextId, modeTextId, parseEnvEntries, releaseUrl, setEnvValue } from "./shared";

describe("app store helpers", () => {
  it("parses .env entries and preserves comments when updating", () => {
    const raw = '# Timezone\nTZ=UTC\nDOMAIN="https://home.local"\n';
    const map = parseEnvEntries(raw);
    expect(map.get("TZ")).toBe("UTC");
    expect(map.get("DOMAIN")).toBe("https://home.local");

    const updated = setEnvValue(raw, "TZ", "Europe/Bucharest");
    expect(updated).toContain("# Timezone");
    expect(updated).toContain("TZ=Europe/Bucharest");
    expect(parseEnvEntries(updated).get("TZ")).toBe("Europe/Bucharest");

    const appended = setEnvValue(updated, "NEW_VAR", "hello world");
    expect(appended).toContain('NEW_VAR="hello world"');
    expect(parseEnvEntries(appended).get("NEW_VAR")).toBe("hello world");
  });

  it("builds safe GitHub release links only for https URLs", () => {
    expect(releaseUrl("https://github.com/jellyfin/jellyfin/", "v10.10.7")).toBe(
      "https://github.com/jellyfin/jellyfin/releases/tag/v10.10.7",
    );
    expect(releaseUrl("javascript:alert(1)", "v1")).toBeUndefined();
    expect(releaseUrl("https://github.com/jellyfin/jellyfin", "")).toBeUndefined();
  });

  it("maps known categories and modes with safe fallbacks", () => {
    expect(categoryTextId("ai")).toBe("storeCategoryAi");
    expect(categoryTextId("monitoring")).toBe("storeCategoryMonitoring");
    expect(categoryTextId("unknown-cat")).toBe("storeCategoryTools");

    expect(modeTextId("curated")).toBe("storeModeCurated");
    expect(modeTextId("override")).toBe("storeModeOverride");
    expect(modeTextId("custom")).toBe("storeModeCustom");
  });
});
