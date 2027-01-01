import { createIntl, createIntlCache } from "react-intl";
import { describe, expect, test } from "vitest";

import en from "../../texts/en.json";
import ro from "../../texts/ro.json";
import { channelErrorText, formatAlert } from "./messages";

const intlFor = (locale: "en" | "ro") =>
  createIntl({ locale, messages: locale === "ro" ? ro : en }, createIntlCache());

describe("alert formatting", () => {
  test("formats Romanian plurals for 1, 2 and 20", () => {
    const roIntl = intlFor("ro");
    expect(
      formatAlert(roIntl, { code: "btrfs_missing_device", params: { count: "1" } }).title,
    ).toContain("1 disc lipsește");
    expect(
      formatAlert(roIntl, { code: "btrfs_missing_device", params: { count: "2" } }).title,
    ).toContain("2 discuri lipsesc");
    expect(
      formatAlert(roIntl, { code: "btrfs_missing_device", params: { count: "20" } }).title,
    ).toContain("20 de discuri lipsesc");
  });

  test("falls back safely on unknown code and missing params", () => {
    const enIntl = intlFor("en");
    const unknown = formatAlert(enIntl, { code: "future_alert", params: {} });
    expect(unknown.title).toContain("future_alert");
    expect(unknown.body).toContain("future_alert");

    const missing = formatAlert(enIntl, { code: "disk_space_low", params: {} });
    expect(missing.title).toBe(en.alertDiskSpaceLowTitle);
    expect(missing.body).toContain("? (?%)");
  });

  test("writes numbers the way the language does", () => {
    const params = { free: "9.3 GiB", percent: "4.5" };
    expect(formatAlert(intlFor("ro"), { code: "disk_space_low", params }).body).toContain(
      "9,3 GiB (4,5%)",
    );
    expect(formatAlert(intlFor("en"), { code: "disk_space_low", params }).body).toContain(
      "9.3 GiB (4.5%)",
    );
  });

  test("maps delivery error codes into plain language", () => {
    const enIntl = intlFor("en");
    expect(channelErrorText(enIntl, "auth_failed")).toBe(en.channelErrorAuthFailed);
    expect(channelErrorText(enIntl, "tls_failed")).toBe(en.channelErrorTlsFailed);
    expect(channelErrorText(enIntl, "unknown_code")).toBe(en.channelErrorSendFailed);
  });
});
