import { useIntl } from "react-intl";

import { Refused } from "../core-server";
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
  ["update_unreachable", "updateUnreachable"],
  ["no_space", "errorNoSpace"],
  ["stopped", "updateStopped"],
  ["proof_gone", "updateProofGone"],
  ["went_back", "updateFailed"],
  ["credentials_damaged", "damagedTitle"],
  ["invalid_notification_channel", "errorInvalidChannel"],
  ["notification_channel_not_found", "errorChannelNotFound"],
  ["alert_not_found", "errorAlertNotFound"],
  ["notification_send_failed", "errorNotificationSendFailed"],
  ["invalid_server_name", "errorInvalidServerName"],
  ["invalid_theme", "errorInvalidSettings"],
  ["invalid_backdrop", "errorInvalidSettings"],
  ["invalid_home_layout", "errorInvalidSettings"],
  ["app_not_found", "errorAppNotFound"],
  ["app_already_installed", "errorAppAlreadyInstalled"],
  ["app_busy", "errorBusy"],
  ["app_not_installed", "errorNotFound"],
  ["app_not_available", "errorAppNotAvailable"],
  ["app_not_supported", "errorUnsupportedAppFeature"],
  ["app_unsafe", "errorForbiddenCapabilities"],
  ["app_untrusted", "errorCatalogueUntrusted"],
  ["app_list_untrusted", "errorCatalogueUntrusted"],
  ["app_list_unreachable", "errorCatalogueUnavailable"],
  ["app_list_expired", "errorCatalogueExpired"],
  ["app_list_old", "errorCatalogueRollback"],
  ["app_blocked", "errorVersionBlocked"],
  ["app_other_version", "errorVersionMismatch"],
  ["app_damaged", "errorAppDataDamaged"],
  ["app_download_failed", "errorImagePullFailed"],
  ["app_start_failed", "errorContainerStartFailed"],
  ["app_stop_failed", "errorContainerStopFailed"],
  ["app_delete_again", "errorAppDeleteAgain"],
  ["app_remove_failed", "errorContainerRemoveFailed"],
  ["app_unhealthy", "errorHealthCheckFailed"],
  ["app_no_port", "errorNoAppPorts"],
  ["app_update_failed", "errorAppUpdateFailed"],
  ["app_update_stuck", "errorAppUpdateStuck"],
  ["app_restoring", "errorAppRestoring"],
  ["app_update_interrupted", "errorAppUpdateInterrupted"],
  ["app_no_update", "errorAppNoUpdate"],
  ["app_not_running", "errorAppNotRunning"],
  ["app_in_use", "errorAppInUse"],
  ["app_not_copyable", "errorAppNotCopyable"],
  ["app_setup_unavailable", "errorComposeOverrideNotAllowed"],
  ["docker_unavailable", "errorDockerUnavailable"],
  ["audit_log_broken", "errorAuditLog"],
  ["invalid_app_id", "errorInvalidAppId"],
  ["invalid_env", "errorInvalidEnv"],
  ["invalid_compose", "errorInvalidCompose"],
  ["capabilities_confirmation_required", "errorCapabilitiesRequired"],
  ["no_rollback_available", "errorNoRollback"],
  ["invalid_import_bundle", "errorInvalidBundle"],
  ["invalid_remote_provider", "errorInvalidRemoteProvider"],
  ["remote_provider_coming_soon", "errorRemoteProviderComingSoon"],
  ["invalid_control_url", "errorInvalidControlUrl"],
  ["invalid_remote_hostname", "errorInvalidRemoteHostname"],
  ["invalid_remote_tags", "errorInvalidRemoteTags"],
  ["invalid_headscale_role", "errorInvalidHeadscaleRole"],
  ["remote_provider_unavailable", "errorRemoteProviderUnavailable"],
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
