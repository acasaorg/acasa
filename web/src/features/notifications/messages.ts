import type { IntlShape } from "react-intl";

import type { Alert } from "../../api";
import type { TextId } from "../../texts/texts";

type AlertKeys = {
  title: TextId;
  body: TextId;
  params?: readonly string[];
  numeric?: readonly string[];
};

const catalog = new Map<string, AlertKeys>([
  ["test_alert", { title: "alertTestTitle", body: "alertTestBody" }],
  [
    "disk_space_low",
    {
      title: "alertDiskSpaceLowTitle",
      body: "alertDiskSpaceLowBody",
      params: ["free", "percent"],
    },
  ],
  [
    "disk_space_critical",
    {
      title: "alertDiskSpaceCriticalTitle",
      body: "alertDiskSpaceCriticalBody",
      params: ["free", "percent"],
    },
  ],
  [
    "disk_space_ok",
    {
      title: "alertDiskSpaceOkTitle",
      body: "alertDiskSpaceOkBody",
      params: ["free", "percent"],
    },
  ],
  ["disk_readonly", { title: "alertDiskReadonlyTitle", body: "alertDiskReadonlyBody" }],
  ["disk_unreadable", { title: "alertDiskUnreadableTitle", body: "alertDiskUnreadableBody" }],
  ["disk_writable", { title: "alertDiskWritableTitle", body: "alertDiskWritableBody" }],
  [
    "btrfs_missing_device",
    {
      title: "alertBtrfsMissingDeviceTitle",
      body: "alertBtrfsMissingDeviceBody",
      numeric: ["count"],
    },
  ],
  [
    "btrfs_readonly",
    { title: "alertBtrfsReadonlyTitle", body: "alertBtrfsReadonlyBody", numeric: ["count"] },
  ],
  ["btrfs_ok", { title: "alertBtrfsOkTitle", body: "alertBtrfsOkBody" }],
  ["hostd_unavailable", { title: "alertHostdUnavailableTitle", body: "alertHostdUnavailableBody" }],
  [
    "hostd_audit_broken",
    { title: "alertHostdAuditBrokenTitle", body: "alertHostdAuditBrokenBody" },
  ],
  [
    "hostd_credentials_damaged",
    { title: "alertHostdCredentialsDamagedTitle", body: "alertHostdCredentialsDamagedBody" },
  ],
  ["hostd_recovered", { title: "alertHostdRecoveredTitle", body: "alertHostdRecoveredBody" }],
  ["database_damaged", { title: "alertDatabaseDamagedTitle", body: "alertDatabaseDamagedBody" }],
  ["database_ok", { title: "alertDatabaseOkTitle", body: "alertDatabaseOkBody" }],
  [
    "memory_low",
    { title: "alertMemoryLowTitle", body: "alertMemoryLowBody", params: ["available"] },
  ],
  ["memory_ok", { title: "alertMemoryOkTitle", body: "alertMemoryOkBody", params: ["available"] }],
  ["clock_wrong", { title: "alertClockWrongTitle", body: "alertClockWrongBody", params: ["year"] }],
  ["clock_ok", { title: "alertClockOkTitle", body: "alertClockOkBody" }],
  [
    "app_update_failed",
    {
      title: "alertAppUpdateFailedTitle",
      body: "alertAppUpdateFailedBody",
      params: ["name", "version", "old"],
    },
  ],
  ["backup_failed", { title: "alertBackupFailedTitle", body: "alertBackupFailedBody" }],
  ["backup_without_apps", { title: "alertBackupAppsTitle", body: "alertBackupAppsBody" }],
  ["backup_late", { title: "alertBackupLateTitle", body: "alertBackupLateBody" }],
  ["backup_ok", { title: "alertBackupOkTitle", body: "alertBackupOkBody" }],
  [
    "app_update_stuck",
    {
      title: "alertAppUpdateStuckTitle",
      body: "alertAppUpdateStuckBody",
      params: ["name", "version"],
    },
  ],
]);

const channelErrors = new Map<string, TextId>([
  ["auth_failed", "channelErrorAuthFailed"],
  ["tls_failed", "channelErrorTlsFailed"],
  ["connection_failed", "channelErrorConnectionFailed"],
  ["timeout", "channelErrorTimeout"],
  ["http_error", "channelErrorHttpError"],
  ["smtp_failed", "channelErrorSmtpFailed"],
  ["invalid_notification_channel", "channelErrorInvalidChannel"],
  ["send_failed", "channelErrorSendFailed"],
]);

/** Translates a channel delivery error code into plain language. */
export function channelErrorText(intl: IntlShape, code: string): string {
  const id = channelErrors.get(code) ?? "channelErrorSendFailed";
  return intl.formatMessage({ id });
}

/** Severity label text ID. Always paired with a visible badge/symbol, never colour alone. */
export function severityTextId(severity: string): TextId {
  switch (severity) {
    case "critical":
      return "alertSeverityCritical";
    case "warning":
      return "alertSeverityWarning";
    default:
      return "alertSeverityInfo";
  }
}

/** Formats an alert's title and body using the shared catalog, falling back safely on unknown codes or missing values. */
export function formatAlert(
  intl: IntlShape,
  alert: Pick<Alert, "code" | "params">,
): { title: string; body: string } {
  const entry = catalog.get(alert.code);
  const raw = alert.params ?? {};
  if (entry) {
    const values: Record<string, string | number> = {};
    for (const key of entry.params ?? []) values[key] = "?";
    // The server writes numbers such as 9.3 GiB the English way.
    const local = (v: string) =>
      intl.locale === "ro" ? v.replace(/^(\d+)\.(\d+( [KMGT]iB)?)$/, "$1,$2") : v;
    for (const [k, v] of Object.entries(raw)) values[k] = local(v) || "?";
    for (const key of entry.numeric ?? []) {
      const parsed = Number(raw[key]);
      values[key] = Number.isFinite(parsed) && raw[key]?.trim() !== "" ? parsed : 0;
    }
    try {
      return {
        title: intl.formatMessage({ id: entry.title }, values),
        body: intl.formatMessage({ id: entry.body }, values),
      };
    } catch {
      // Fall through to safe unknown fallback if a required placeholder was omitted.
    }
  }
  const code = alert.code || "unknown";
  return {
    title: intl.formatMessage({ id: "alertUnknownTitle" }, { code }),
    body: intl.formatMessage({ id: "alertUnknownBody" }, { code }),
  };
}
