import { useIntl } from "react-intl";

import { Refused } from "../server";
import { duration } from "./format";
import type { TextId } from "./texts";

// Pairs, because the check for leaked secrets reads "password: ..." as one.
const sentences = new Map<string, TextId>([
  ["offline", "errorOffline"],
  ["wrong_setup_code", "errorWrongSetupCode"],
  ["already_claimed", "errorAlreadyClaimed"],
  ["bad_name", "errorBadName"],
  ["name_taken", "errorNameTaken"],
  ["password_too_short", "errorPasswordTooShort"],
  ["password_too_long", "errorPasswordTooLong"],
  ["password_common", "errorPasswordCommon"],
  ["password_same", "errorPasswordSame"],
  ["wrong_name_or_password", "errorWrongSignIn"],
  ["first_password_expired", "errorFirstPasswordExpired"],
  ["too_many_attempts", "errorTooManyAttempts"],
  ["busy", "errorBusy"],
  ["not_found", "errorNotFound"],
  ["host_unavailable", "errorHostUnavailable"],
  ["updating", "errorUpdating"],
  ["update_changed", "errorUpdateChanged"],
  ["update_untrusted", "updateUntrusted"],
  ["no_space", "errorNoSpace"],
  ["stopped", "updateStopped"],
  ["proof_gone", "updateProofGone"],
  ["went_back", "updateFailed"],
  ["credentials_damaged", "damagedTitle"],
  ["invalid_notification_channel", "errorInvalidChannel"],
  ["notification_channel_not_found", "errorChannelNotFound"],
  ["alert_not_found", "errorAlertNotFound"],
  ["notification_send_failed", "errorNotificationSendFailed"],
]);

/** Says in the person's language why something didn't work. */
export function useProblemText(): (error: Error) => string {
  const intl = useIntl();
  return (error) => {
    const refused = error instanceof Refused ? error : new Refused("internal_error");
    const id = sentences.get(refused.code) ?? "errorGeneral";
    return intl.formatMessage({ id }, { wait: duration(intl, refused.wait || 1) });
  };
}
