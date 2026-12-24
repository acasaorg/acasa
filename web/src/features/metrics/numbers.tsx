import { type ReactNode, useState } from "react";
import { FormattedMessage, FormattedRelativeTime, useIntl } from "react-intl";

import type { Metrics } from "../../api";
import { size } from "../../texts/format";
import type { TextId } from "../../texts/texts";

function Fact({
  title,
  children,
  below,
}: {
  title: TextId;
  children: ReactNode;
  below?: ReactNode;
}) {
  return (
    <div className="grid content-start gap-1 border-t border-line py-5 wide:border-t-0 wide:not-first:border-l wide:not-first:pl-6">
      <dt className="text-sm text-soft">
        <FormattedMessage id={title} />
      </dt>
      <dd className="text-xl font-semibold">{children}</dd>
      {below && <dd className="text-sm text-soft">{below}</dd>}
    </div>
  );
}

/** What an admin sees. A number that the server can't measure is left out. */
export function Numbers({ now, old }: { now: Metrics; old: boolean }) {
  const intl = useIntl();
  const {
    disk_total_bytes: disk,
    disk_used_bytes: diskUsed,
    memory_total_bytes: memory,
    memory_used_bytes: memoryUsed,
    cpu_percent: busy,
    temperature_celsius: degrees,
  } = now;
  return (
    <section>
      {old && (
        <p className="pb-3 text-soft">
          <FormattedMessage id="lastKnown" values={{ ago: <Ago since={now.at} /> }} />
        </p>
      )}
      <dl className="grid border-line wide:grid-cols-3 wide:gap-6 wide:border-t">
        {disk !== undefined && diskUsed !== undefined && (
          <Fact
            title="spaceTitle"
            below={
              <FormattedMessage
                id="spaceUsed"
                values={{ used: size(intl, diskUsed), total: size(intl, disk) }}
              />
            }
          >
            <FormattedMessage id="spaceFree" values={{ size: size(intl, disk - diskUsed) }} />
          </Fact>
        )}
        {memory !== undefined && memoryUsed !== undefined && (
          <Fact title="memoryTitle">
            <FormattedMessage
              id="spaceUsed"
              values={{ used: size(intl, memoryUsed), total: size(intl, memory) }}
            />
          </Fact>
        )}
        {busy !== undefined && (
          <Fact
            title="processorTitle"
            below={
              degrees !== undefined && (
                <FormattedMessage
                  id="processorTemperature"
                  values={{ degrees: intl.formatNumber(degrees, { maximumFractionDigits: 0 }) }}
                />
              )
            }
          >
            <FormattedMessage
              id="processorBusy"
              values={{
                percent: intl.formatNumber(busy / 100, {
                  style: "percent",
                  maximumFractionDigits: 0,
                }),
              }}
            />
          </Fact>
        )}
      </dl>
    </section>
  );
}

/** "5 minutes ago", and it keeps counting. */
function Ago({ since }: { since: string }) {
  const [seconds] = useState(() =>
    Math.min(0, Math.round((Date.parse(since) - Date.now()) / 1000)),
  );
  return (
    <FormattedRelativeTime
      value={seconds}
      unit="second"
      numeric="auto"
      updateIntervalInSeconds={5}
    />
  );
}
