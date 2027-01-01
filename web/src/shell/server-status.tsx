import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import brand from "../../../internal/brand/brand.json";
import { useLost } from "../features/live/live";
import { plain } from "../features/selfupdate/result";
import { systemSpecs, updates } from "../server";
import { uptime } from "../texts/uptime";
import { Button } from "../ui/button";
import { Dialog } from "../ui/dialog";
import { Facts } from "../ui/facts";
import { useInside } from "./inside";

/** Whether this browser reaches the server, and its version, which tells more. Without
 * a connection, the last known version stays. */
export function ServerStatus() {
  const intl = useIntl();
  const { live } = useInside();
  const isLost = useLost(live);
  const { data: specs } = useQuery(systemSpecs);
  const [isOpen, setOpen] = useState(false);
  const version = specs
    ? `v${plain(specs.acasa_version)}`
    : intl.formatMessage({ id: "serverVersionUnknown" });
  const about = intl.formatMessage({ id: "settingsAboutTitle" });
  return (
    <div className="flex min-h-11 items-center gap-2.5 pl-4 text-[0.8125rem] text-on-surface-variant">
      <span
        aria-hidden="true"
        className={`size-2 shrink-0 rounded-full ${isLost ? "bg-problem" : "bg-good"}`}
      />
      <output className={isLost ? "text-problem" : ""}>
        <FormattedMessage id={isLost ? "serverOffline" : "serverOnline"} />
      </output>
      <button
        type="button"
        aria-haspopup="dialog"
        aria-label={`${version}, ${about}`}
        title={about}
        onClick={() => setOpen(true)}
        className="state ml-auto min-h-11 rounded-full px-4 wrap-anywhere"
      >
        {version}
      </button>
      {isOpen && <AboutServer onClose={() => setOpen(false)} />}
    </div>
  );
}

function AboutServer({ onClose }: { onClose: () => void }) {
  const intl = useIntl();
  const { data: specs } = useQuery(systemSpecs);
  const unknown = <FormattedMessage id="serverVersionUnknown" />;
  return (
    <Dialog title={<FormattedMessage id="settingsAboutTitle" />} onClose={onClose}>
      <Facts
        facts={[
          {
            name: <FormattedMessage id="settingsServerNameLabel" />,
            value: specs?.hostname ?? unknown,
          },
          {
            name: <FormattedMessage id="storeMetaVersion" />,
            value: specs ? `${brand.name} ${plain(specs.acasa_version)}` : unknown,
          },
          { name: <FormattedMessage id="specsOs" />, value: specs?.os_name ?? unknown },
          {
            name: <FormattedMessage id="specsUptime" />,
            value: specs ? uptime(intl, specs.uptime_seconds) : unknown,
          },
        ]}
      />
      <Button look="tonal" type="button" onClick={onClose} className="justify-self-end">
        <FormattedMessage id="done" />
      </Button>
    </Dialog>
  );
}

/** Tells an admin on every page that there is a new version. */
export function UpdateNews() {
  const { data } = useQuery(updates);
  const offer = data?.offer;
  // One that didn't work here isn't announced again.
  if (!offer || offer.went_back) return null;
  return (
    <Link
      to="/settings/$section"
      params={{ section: "updates" }}
      className="state flex min-h-11 items-center rounded-full px-4 text-[0.8125rem] font-medium text-primary"
    >
      <FormattedMessage id="updateNew" values={{ version: plain(offer.version) }} />
    </Link>
  );
}
