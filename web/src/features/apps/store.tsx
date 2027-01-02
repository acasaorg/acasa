import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { storeApps } from "./queries";
import { useInside } from "../../shell/inside";
import { useProblemText } from "../../texts/problems";
import { Refused } from "../../server";
import { Button } from "../../ui/button";
import { Chip, SearchField, SegmentedControl } from "../../ui/controls";
import { Problem } from "../../ui/form";
import { EmptyState, Skeleton } from "../../ui/states";
import { Page } from "../../shell/page";
import { categoryTextId } from "./shared";
import { StoreCard } from "./store-card";

const cards = "grid grid-cols-1 gap-4 wide:grid-cols-2 two:grid-cols-3";

/** The catalogue, and everything that is installed. */
export function AppStore() {
  const intl = useIntl();
  const { person } = useInside();
  const say = useProblemText();
  const isAdmin = person.role === "admin";

  const { data: apps, isPending, error } = useQuery(storeApps);
  const [tab, setTab] = useState<"discover" | "installed">("discover");
  const [category, setCategory] = useState<string>("all");
  const [search, setSearch] = useState("");

  const allApps = apps ?? [];
  const categories = Array.from(new Set(allApps.map((a) => a.category))).toSorted((a, b) =>
    a.localeCompare(b),
  );

  const needle = search.trim().toLowerCase();
  const visible = allApps.filter((app) => {
    if (tab === "installed" && !app.installed) return false;
    if (category !== "all" && app.category !== category) return false;
    if (!needle) return true;
    return (
      app.name.toLowerCase().includes(needle) ||
      app.description.toLowerCase().includes(needle) ||
      app.id.toLowerCase().includes(needle) ||
      (app.developer ?? "").toLowerCase().includes(needle)
    );
  });

  const isNoneInstalled = tab === "installed" && !allApps.some(({ installed }) => installed);
  const showAll = () => {
    setTab("discover");
    setCategory("all");
    setSearch("");
  };

  return (
    <Page title="storeTitle" intro="storeIntro">
      {isAdmin && <Offers />}

      <div className="flex flex-wrap items-center gap-3">
        <SegmentedControl
          label={intl.formatMessage({ id: "storeTitle" })}
          value={tab}
          onChange={setTab}
          options={[
            { value: "discover", label: <FormattedMessage id="storeDiscover" /> },
            { value: "installed", label: <FormattedMessage id="storeCategoryInstalled" /> },
          ]}
        />
        <SearchField
          label={intl.formatMessage({ id: "storeSearchPlaceholder" })}
          value={search}
          onChange={setSearch}
        />
      </div>
      {categories.length > 1 && (
        <div className="-mt-2 flex flex-wrap items-center gap-2">
          {["all", ...categories].map((id) => (
            <Chip key={id} isOn={category === id} onClick={() => setCategory(id)}>
              <FormattedMessage id={id === "all" ? "storeCategoryAll" : categoryTextId(id)} />
            </Chip>
          ))}
        </div>
      )}

      {isPending && (
        <div className={cards}>
          <Skeleton className="h-84" />
          <Skeleton className="h-84" />
          <Skeleton className="h-84" />
        </div>
      )}

      {error && <Problem>{say(error)}</Problem>}

      {apps && visible.length === 0 && (
        <EmptyState
          icon={isNoneInstalled ? "apps" : "search"}
          text={<FormattedMessage id={isNoneInstalled ? "storeNoneInstalled" : "storeEmpty"} />}
        >
          <Button look="tonal" onClick={showAll}>
            <FormattedMessage id="storeShowAll" />
          </Button>
        </EmptyState>
      )}

      {visible.length > 0 && (
        <ul className={cards}>
          {visible.map((app) => (
            <StoreCard key={app.id} app={app} isAdmin={isAdmin} />
          ))}
        </ul>
      )}
    </Page>
  );
}

/** Why nothing can be installed right now. */
function Offers() {
  const say = useProblemText();
  const { data: offers } = useQuery({ ...storeApps, select: (store) => store.offers });
  switch (offers) {
    case "not_yet":
    case "loading":
      return (
        <output className="rounded-tile bg-surface-container px-4.5 py-3.5">
          <FormattedMessage id={offers === "loading" ? "storeOffersLoading" : "storeOffersNone"} />
        </output>
      );
    case "unreachable":
    case "untrusted":
      return <Problem>{say(new Refused(`app_list_${offers}`))}</Problem>;
    default:
      return null;
  }
}
