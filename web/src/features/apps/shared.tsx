import { FormattedMessage } from "react-intl";

import type { CapabilityReportBody } from "../../api";
import type { TextId } from "../../texts/texts";
import { StatusPill } from "../../ui/controls";

const categoryMap: Record<string, TextId> = {
  ai: "storeCategoryAi",
  media: "storeCategoryMedia",
  files: "storeCategoryFiles",
  network: "storeCategoryNetwork",
  passwords: "storeCategoryPasswords",
  monitoring: "storeCategoryMonitoring",
  photos: "storeCategoryPhotos",
  documents: "storeCategoryDocuments",
  home: "storeCategoryHome",
  tools: "storeCategoryTools",
};

export function categoryTextId(category: string): TextId {
  return categoryMap[category.toLowerCase()] ?? "storeCategoryTools";
}

export function modeTextId(mode: string): TextId {
  switch (mode) {
    case "override":
      return "storeModeOverride";
    case "custom":
      return "storeModeCustom";
    default:
      return "storeModeCurated";
  }
}

/** Builds a safe GitHub release URL from a repo URL and release tag. */
export function releaseUrl(sourceUrl?: string, tag?: string): string | undefined {
  if (!sourceUrl || !tag) return undefined;
  const base = sourceUrl.trim().replace(/\/+$/, "");
  if (!base.startsWith("https://")) return undefined;
  return `${base}/releases/tag/${encodeURIComponent(tag)}`;
}

/** Parses KEY=VALUE pairs from a raw .env text for the guided form view. */
export function parseEnvEntries(raw: string): Map<string, string> {
  const out = new Map<string, string>();
  for (const line of raw.split(/\r?\n/)) {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith("#")) continue;
    const eq = trimmed.indexOf("=");
    if (eq <= 0) continue;
    const key = trimmed.slice(0, eq).trim();
    let val = trimmed.slice(eq + 1).trim();
    if (
      (val.startsWith('"') && val.endsWith('"') && val.length >= 2) ||
      (val.startsWith("'") && val.endsWith("'") && val.length >= 2)
    ) {
      val = val.slice(1, -1);
    }
    if (key) out.set(key, val);
  }
  return out;
}

/** Updates or appends a single KEY=VALUE line while preserving existing comments and order. */
export function setEnvValue(raw: string, key: string, value: string): string {
  const encoded = /[\s#"'$]/.test(value)
    ? `"${value.replaceAll("\\", "\\\\").replaceAll('"', '\\"')}"`
    : value;
  const lines = raw ? raw.split(/\r?\n/) : [];
  let replaced = false;
  const next = lines.map((line) => {
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith("#")) return line;
    const eq = trimmed.indexOf("=");
    if (eq <= 0) return line;
    if (trimmed.slice(0, eq).trim() === key) {
      replaced = true;
      return `${key}=${encoded}`;
    }
    return line;
  });
  if (!replaced) {
    if (next.length > 0 && next[next.length - 1] === "") {
      next.splice(next.length - 1, 0, `${key}=${encoded}`);
    } else {
      next.push(`${key}=${encoded}`);
    }
  }
  return `${next.join("\n").replace(/\n+$/, "")}\n`;
}

/** Displays parsed Compose services, images, and any elevated host capability warnings. */
export function CapabilitySummary({
  report,
  confirmed,
  onConfirmChange,
  requireConfirm,
}: {
  report: CapabilityReportBody | null;
  confirmed: boolean;
  onConfirmChange: (next: boolean) => void;
  requireConfirm?: boolean;
}) {
  if (!report && !requireConfirm) return null;
  const warnings = report?.warnings ?? [];
  const hasWarnings = warnings.length > 0 || Boolean(requireConfirm);

  return (
    <div className="bg-surface-container-high grid gap-3 rounded-tile p-4 text-sm">
      {report && report.services.length > 0 && (
        <div className="flex flex-wrap items-center gap-2">
          {report.services.map((svc) => (
            <StatusPill key={svc}>{svc}</StatusPill>
          ))}
        </div>
      )}

      {!hasWarnings ? (
        <p className="text-on-surface-variant">
          <FormattedMessage id="storeComposeNoWarnings" />
        </p>
      ) : (
        <div className="grid gap-2.5">
          <p className="font-semibold text-problem">
            <FormattedMessage id="storeComposeWarningsTitle" />
          </p>
          {warnings.length > 0 && (
            <ul className="grid gap-1.5">
              {warnings.map((w) => (
                <li
                  key={`${w.service}:${w.kind}:${w.detail}`}
                  className="rounded-field border border-outline-variant bg-surface px-3 py-2 text-sm"
                >
                  <span className="font-semibold text-on-surface">{w.service}</span>
                  {" · "}
                  <code className="font-mono text-problem">{w.kind}</code>
                  {w.detail ? ` (${w.detail})` : ""}
                </li>
              ))}
            </ul>
          )}
          <label className="flex min-h-11 cursor-pointer items-center gap-3 text-sm font-medium text-on-surface">
            <input
              type="checkbox"
              className="size-5 shrink-0 accent-primary"
              checked={confirmed}
              onChange={(event) => onConfirmChange(event.target.checked)}
            />
            <span>
              <FormattedMessage id="storeComposeConfirmCheck" />
            </span>
          </label>
        </div>
      )}
    </div>
  );
}
