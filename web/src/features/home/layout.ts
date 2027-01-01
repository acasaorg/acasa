import type { Account, WidgetPref } from "../../api";
import type { TextId } from "../../texts/texts";

export type WidgetId = WidgetPref["id"];
export type WidgetSize = WidgetPref["size"];

/** Where a widget is: in the numbers at the top, as the apps, or in the cards below. */
type Place = "numbers" | "apps" | "cards";

type WidgetMeta = {
  id: WidgetId;
  labelId: TextId;
  place: Place;
  adminOnly?: true;
  defaultVisible: boolean;
  defaultSize: WidgetSize;
};

const number = (id: WidgetId, labelId: TextId): WidgetMeta => ({
  id,
  labelId,
  place: "numbers",
  adminOnly: true,
  defaultVisible: true,
  defaultSize: "compact",
});

/** The home screen until somebody changes it. */
export const WIDGET_CATALOG: readonly WidgetMeta[] = [
  number("storage", "navStorage"),
  number("cpu", "processorTitle"),
  number("memory", "memoryTitle"),
  number("backups", "homeWidgetBackups"),
  {
    id: "apps",
    labelId: "homeWidgetApps",
    place: "apps",
    defaultVisible: true,
    defaultSize: "wide",
  },
  {
    id: "addresses",
    labelId: "homeWidgetAddresses",
    place: "cards",
    defaultVisible: true,
    defaultSize: "wide",
  },
  {
    id: "network",
    labelId: "homeWidgetNetwork",
    place: "cards",
    adminOnly: true,
    defaultVisible: true,
    defaultSize: "wide",
  },
  {
    id: "activity",
    labelId: "homeWidgetActivity",
    place: "cards",
    adminOnly: true,
    defaultVisible: false,
    defaultSize: "wide",
  },
  {
    id: "alerts",
    labelId: "homeWidgetAlerts",
    place: "cards",
    defaultVisible: false,
    defaultSize: "wide",
  },
];

const PLACES: Place[] = ["numbers", "apps", "cards"];

export const placeOf = (id: WidgetId): Place =>
  WIDGET_CATALOG.find((w) => w.id === id)?.place ?? "cards";

export function allowedWidgetsFor(role: Account["role"]): WidgetMeta[] {
  return WIDGET_CATALOG.filter((w) => role === "admin" || !w.adminOnly);
}

export function defaultLayoutFor(role: Account["role"]): WidgetPref[] {
  return allowedWidgetsFor(role).map((w) => ({
    id: w.id,
    visible: role === "member" && w.id === "alerts" ? true : w.defaultVisible,
    size: w.defaultSize,
  }));
}

/** Merges server-saved widget prefs with role permissions and any new catalog widgets. */
export function resolveLayout(role: Account["role"], saved?: readonly WidgetPref[]): WidgetPref[] {
  const defaults = defaultLayoutFor(role);
  if (!saved || saved.length === 0) return defaults;
  const allowed = new Map(defaults.map((w) => [w.id, w]));
  const result: WidgetPref[] = [];
  const seen = new Set<WidgetId>();

  for (const item of saved) {
    if (!allowed.has(item.id) || seen.has(item.id)) continue;
    seen.add(item.id);
    result.push({
      id: item.id,
      visible: item.visible,
      size: item.size === "wide" ? "wide" : "compact",
    });
  }
  for (const fallback of defaults) {
    if (!seen.has(fallback.id)) result.push(fallback);
  }
  // A layout of an earlier version can mix the places. In each, its order stays.
  return PLACES.flatMap((place) => result.filter(({ id }) => placeOf(id) === place));
}

/** Whether a widget can move there. It stays in its place. */
export function canMove(list: readonly WidgetPref[], id: WidgetId, direction: -1 | 1): boolean {
  const other = list[list.findIndex((w) => w.id === id) + direction];
  return other !== undefined && placeOf(other.id) === placeOf(id);
}

export function toggleWidget(list: readonly WidgetPref[], id: WidgetId): WidgetPref[] {
  return list.map((w) => (w.id === id ? { ...w, visible: !w.visible } : w));
}

export function resizeWidget(
  list: readonly WidgetPref[],
  id: WidgetId,
  size: WidgetSize,
): WidgetPref[] {
  return list.map((w) => (w.id === id ? { ...w, size } : w));
}

export function moveWidget(
  list: readonly WidgetPref[],
  id: WidgetId,
  direction: -1 | 1,
): WidgetPref[] {
  const index = list.findIndex((w) => w.id === id);
  const target = index + direction;
  if (index < 0 || !canMove(list, id, direction)) return [...list];
  const next = [...list];
  const item = next[index];
  const swap = next[target];
  if (!item || !swap) return next;
  next[index] = swap;
  next[target] = item;
  return next;
}

export function widgetLabelId(id: WidgetId): TextId {
  return WIDGET_CATALOG.find((w) => w.id === id)?.labelId ?? "homeWidgetApps";
}
