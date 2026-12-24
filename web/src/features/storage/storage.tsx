import { queryOptions, useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { type Disk, listDisks } from "../../api";
import { ask, Refused } from "../../server";
import { useInside } from "../../shell/inside";
import { NotHere } from "../../shell/not-here";
import { Page } from "../../shell/page";
import { size } from "../../texts/format";
import { useProblemText } from "../../texts/problems";
import { Ago } from "../../ui/ago";
import { Button } from "../../ui/button";
import { Problem } from "../../ui/form";
import { useLost } from "../live/live";

const disks = queryOptions({
  queryKey: ["disks"],
  queryFn: () => ask(listDisks()),
  // The live connection doesn't say yet when somebody plugs a disk in, so the page
  // asks again whenever it is opened or looked at.
  staleTime: 0,
});

export function Storage() {
  const { person } = useInside();
  return person.role === "admin" ? <Disks /> : <NotHere />;
}

function Disks() {
  const { live } = useInside();
  const lost = useLost(live);
  const { data, error, isFetching, refetch, dataUpdatedAt } = useQuery(disks);
  const say = useProblemText();
  const isServer = error instanceof Refused && error.code === "internal_error";
  return (
    <Page title="navStorage" intro="storageIntro">
      <section className="grid justify-items-start gap-5">
        {error && (
          <>
            <Problem>{isServer ? <FormattedMessage id="storageProblem" /> : say(error)}</Problem>
            <Button look="quiet" busy={isFetching} onClick={() => void refetch()}>
              <FormattedMessage id="tryAgain" />
            </Button>
          </>
        )}
        {data && (lost || error) && (
          <p className="text-soft">
            <FormattedMessage
              id="lastKnown"
              values={{ ago: <Ago since={new Date(dataUpdatedAt).toISOString()} /> }}
            />
          </p>
        )}
        {data?.disks.length === 0 && (
          <p className="text-soft">
            <FormattedMessage id="storageNone" />
          </p>
        )}
        {data && data.disks.length > 0 && (
          <ul className="w-full">
            {data.disks.map((disk) => (
              <Row key={disk.name} disk={disk} />
            ))}
          </ul>
        )}
        {!data && !error && <Placeholder />}
      </section>
    </Page>
  );
}

function Row({ disk }: { disk: Disk }) {
  const intl = useIntl();
  const labels = [...new Set(disk.contents.flatMap(({ label }) => label ?? []))];
  const facts: { key: string; text: ReactNode }[] = [];
  if (disk.size_bytes > 0) facts.push({ key: "size", text: size(intl, disk.size_bytes) });
  facts.push({ key: "name", text: disk.name });
  if (disk.serial)
    facts.push({
      key: "serial",
      text: <FormattedMessage id="diskSerial" values={{ serial: disk.serial }} />,
    });
  if (labels.length > 0)
    facts.push({
      key: "labels",
      text: <FormattedMessage id="diskLabels" values={{ names: intl.formatList(labels) }} />,
    });
  if (disk.read_only)
    facts.push({ key: "read-only", text: <FormattedMessage id="diskReadOnly" /> });
  return (
    <li className="grid gap-1 border-b border-line py-4 wrap-anywhere wide:grid-cols-2 wide:items-center wide:gap-x-6">
      <div>
        <p className="text-lg font-semibold">
          {disk.model ?? <FormattedMessage id="diskNoModel" />}
        </p>
        <p className="text-sm text-soft">
          {facts.map(({ key, text }, i) => (
            <span key={key}>
              {i > 0 && " · "}
              {text}
            </span>
          ))}
        </p>
      </div>
      <p>
        <Use disk={disk} />
      </p>
    </li>
  );
}

const managers = new Map([
  ["zfs", "ZFS"],
  ["lvm", "LVM"],
  ["ceph", "Ceph"],
  ["btrfs", "Btrfs"],
]);

/** What the disk is used for. A newer server may know more uses: they count as in use. */
function Use({ disk: { use, unclear, pool = "" } }: { disk: Disk }) {
  switch (use) {
    case "system":
      return <FormattedMessage id="diskSystem" />;
    case "pool":
      return pool === "luks" ? (
        <FormattedMessage id="diskLocked" />
      ) : (
        <FormattedMessage id="diskPool" values={{ system: managers.get(pool) ?? pool }} />
      );
    case "data":
      return <FormattedMessage id="diskData" />;
    case "nothing_found":
      return <FormattedMessage id="diskNothing" />;
    default:
      return <FormattedMessage id={unclear ? "diskUnclear" : "diskInUse"} />;
  }
}

/** Shaped like the list. */
function Placeholder() {
  const intl = useIntl();
  return (
    <output
      aria-label={intl.formatMessage({ id: "storageLoading" })}
      className="block w-full animate-pulse"
    >
      {[1, 2, 3].map((n) => (
        <span key={n} className="grid gap-2 border-b border-line py-4">
          <span className="h-6 w-56 max-w-full rounded-field bg-card" />
          <span className="h-4 w-72 max-w-full rounded-field bg-card" />
        </span>
      ))}
    </output>
  );
}
