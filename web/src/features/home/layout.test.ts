import { describe, expect, test } from "vitest";

import {
  canMove,
  defaultLayoutFor,
  moveWidget,
  resizeWidget,
  resolveLayout,
  toggleWidget,
} from "./layout";

describe("home layout helpers", () => {
  test("admin defaults include telemetry, backups, addresses and apps", () => {
    const layout = defaultLayoutFor("admin");
    const visible = layout.filter((w) => w.visible).map((w) => w.id);
    expect(visible).toEqual([
      "storage",
      "cpu",
      "memory",
      "backups",
      "apps",
      "addresses",
      "network",
    ]);
  });

  test("member defaults exclude admin-only widgets", () => {
    const layout = defaultLayoutFor("member");
    expect(layout.map((w) => w.id)).toEqual(["apps", "addresses", "alerts"]);
    expect(layout.every((w) => w.visible)).toBe(true);
  });

  test("resolveLayout strips admin widgets for members and appends missing defaults", () => {
    const merged = resolveLayout("member", [
      { id: "cpu", visible: true, size: "wide" },
      { id: "addresses", visible: true, size: "compact" },
    ]);
    expect(merged).toEqual([
      { id: "apps", visible: true, size: "wide" },
      { id: "addresses", visible: true, size: "compact" },
      { id: "alerts", visible: true, size: "wide" },
    ]);
  });

  test("toggle, resize and move operate immutably", () => {
    const base = defaultLayoutFor("admin");
    const toggled = toggleWidget(base, "cpu");
    expect(toggled.find((w) => w.id === "cpu")?.visible).toBe(false);

    const resized = resizeWidget(toggled, "cpu", "wide");
    expect(resized.find((w) => w.id === "cpu")?.size).toBe("wide");

    const moved = moveWidget(resized, "cpu", -1);
    expect(moved[0]?.id).toBe("cpu");
    expect(moved[1]?.id).toBe("storage");
  });

  test("a widget stays in its place on the page", () => {
    const base = defaultLayoutFor("admin");
    expect(moveWidget(base, "addresses", -1)).toEqual(base);
    expect(moveWidget(base, "storage", -1)).toEqual(base);
    expect(canMove(base, "addresses", 1)).toBe(true);
  });

  test("a layout of an earlier version keeps its order inside each place", () => {
    const ids = resolveLayout("admin", [
      { id: "network", visible: true, size: "wide" },
      { id: "memory", visible: true, size: "compact" },
      { id: "apps", visible: false, size: "wide" },
      { id: "cpu", visible: true, size: "compact" },
    ]).map(({ id }) => id);
    expect(ids.slice(0, 2)).toEqual(["memory", "cpu"]);
    expect(ids.indexOf("apps")).toBe(4);
    expect(ids[5]).toBe("network");
  });
});
