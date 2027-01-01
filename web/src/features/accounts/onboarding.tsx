import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { hostNetwork, httpsStatus } from "../../server";
import { usePreferences } from "../../shell/look";
import { useProblemText } from "../../texts/problems";
import type { TextId } from "../../texts/texts";
import { Button } from "../../ui/button";
import { CopyChip, StatusPill } from "../../ui/controls";
import { Card } from "../../ui/card";
import { Problem } from "../../ui/form";
import { Icon, IconCircle, type IconName } from "../../ui/icons";
import { localAddresses } from "../home/addresses";

/**
 * Calm, non-blocking 2-step post-claim orientation card for admins.
 * Persists completion to the server so it follows the owner across every device.
 */
export function OnboardingGuide() {
  const intl = useIntl();
  const navigate = useNavigate();
  const say = useProblemText();
  const { preferences, isKnown, change, error } = usePreferences();
  const finish = () => change({ onboarding_completed: true });
  const { data: https } = useQuery(httpsStatus);
  const { data: net } = useQuery(hostNetwork);
  const [step, setStep] = useState<2 | 3>(2);

  if (!isKnown || preferences.onboarding_completed) return null;

  const addresses = [
    ...(https?.domain
      ? [
          {
            label: intl.formatMessage({ id: "widgetAddressesHttps" }),
            value: `https://${https.domain}`,
          },
        ]
      : []),
    ...(net?.mdns_hostname
      ? [
          {
            label: intl.formatMessage({ id: "widgetAddressesMdns" }),
            value: `http://${net.mdns_hostname}`,
          },
        ]
      : []),
    ...localAddresses(net).map(({ name, ip }) => ({
      label: `${intl.formatMessage({ id: "widgetAddressesLocal" })} · ${name}`,
      value: `http://${ip}`,
    })),
  ];
  if (addresses.length === 0) {
    addresses.push({
      label: intl.formatMessage({ id: "widgetAddressesCurrent" }),
      value: window.location.origin,
    });
  }

  return (
    <Card className="grid grid-cols-1 gap-5">
      {error && <Problem>{say(error)}</Problem>}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2.5">
          <IconCircle name="shield" />
          <StatusPill>
            <FormattedMessage id="onboardingStep" values={{ current: step, total: 3 }} />
          </StatusPill>
        </div>
        <Button look="quiet" onClick={finish}>
          <FormattedMessage id="onboardingSkip" />
        </Button>
      </div>

      {step === 2 ? (
        <div className="grid gap-4">
          <div className="grid gap-1.5">
            <h2 className="text-xl">
              <FormattedMessage id="onboardingSecurityTitle" />
            </h2>
            <p className="max-w-[65ch] text-on-surface-variant">
              <FormattedMessage id="onboardingSecurityIntro" />
            </p>
          </div>

          <div className="bg-surface-container-high grid gap-2 rounded-tile p-4">
            <div className="flex items-center gap-2">
              <StatusPill>
                <FormattedMessage
                  id={
                    https?.request_secure ? "widgetAddressesHttpsBadge" : "widgetAddressesHttpBadge"
                  }
                />
              </StatusPill>
              <p className="font-semibold text-on-surface">
                <FormattedMessage
                  id={
                    https?.request_secure
                      ? "onboardingHttpsSecureTitle"
                      : "onboardingHttpsPlainTitle"
                  }
                />
              </p>
            </div>
            <p className="text-sm text-on-surface-variant">
              <FormattedMessage
                id={
                  https?.request_secure ? "onboardingHttpsSecureText" : "onboardingHttpsPlainText"
                }
              />
            </p>
          </div>

          {!https?.request_secure && (
            <div className="grid gap-2">
              <p className="text-sm font-semibold text-on-surface-variant">
                <FormattedMessage id="onboardingHttpsOptionsTitle" />
              </p>
              <ul className="grid gap-2 text-sm text-on-surface wide:grid-cols-3">
                <li className="bg-surface-container-high rounded-field p-3">
                  <FormattedMessage id="onboardingHttpsOptionTailscale" />
                </li>
                <li className="bg-surface-container-high rounded-field p-3">
                  <FormattedMessage id="onboardingHttpsOptionProvider" />
                </li>
                <li className="bg-surface-container-high rounded-field p-3">
                  <FormattedMessage id="onboardingHttpsOptionDomain" />
                </li>
              </ul>
            </div>
          )}

          <div className="flex flex-wrap gap-3">
            <Button type="button" onClick={() => setStep(3)}>
              <FormattedMessage id="onboardingContinue" />
            </Button>
          </div>
        </div>
      ) : (
        <div className="grid gap-5">
          <div className="grid gap-1.5">
            <h2 className="text-xl">
              <FormattedMessage id="onboardingReadyTitle" />
            </h2>
            <p className="max-w-[65ch] text-on-surface-variant">
              <FormattedMessage id="onboardingReadyIntro" />
            </p>
          </div>

          <div className="grid gap-2.5 wide:grid-cols-2">
            {addresses.slice(0, 4).map((addr) => (
              <CopyChip key={addr.value} label={addr.label} value={addr.value} />
            ))}
          </div>

          <div className="grid gap-2.5">
            <p className="text-sm font-semibold text-on-surface-variant">
              <FormattedMessage id="onboardingNextStepsTitle" />
            </p>
            <div className="flex flex-wrap gap-2.5">
              <Next
                icon="storage"
                text="onboardingNextStorage"
                go={() => void navigate({ to: "/storage" })}
              />
              <Next
                icon="settings"
                text="onboardingNextSettings"
                go={() => void navigate({ to: "/settings" })}
              />
              <Next
                icon="alerts"
                text="onboardingNextAlerts"
                go={() =>
                  void navigate({
                    to: "/settings/$section",
                    params: { section: "notifications" },
                  })
                }
              />
            </div>
          </div>

          <div className="flex flex-wrap gap-3">
            <Button type="button" onClick={finish}>
              <FormattedMessage id="onboardingFinish" />
            </Button>
          </div>
        </div>
      )}
    </Card>
  );
}

const Next = ({ icon, text, go }: { icon: IconName; text: TextId; go: () => void }) => (
  <Button look="quiet" onClick={go}>
    <Icon name={icon} className="size-5" />
    <FormattedMessage id={text} />
  </Button>
);
