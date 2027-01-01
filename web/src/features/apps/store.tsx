import { useMutation, useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { exportAppConfigs } from "../../api";
import { ask } from "../../server";
import { storeApps } from "./queries";
import { useInside } from "../../shell/inside";
import { useProblemText } from "../../texts/problems";
import { Button } from "../../ui/button";
import { Chip, SearchField, SegmentedControl } from "../../ui/controls";
import { Problem } from "../../ui/form";
import { tell } from "../../ui/message";
import { EmptyState, Skeleton } from "../../ui/states";
import { Page } from "../../shell/page";
import { CustomAppDialog } from "./custom-dialog";
import { ImportBundleDialog } from "./import-dialog";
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
  const [showCustom, setShowCustom] = useState(false);
  const [showImport, setShowImport] = useState(false);

  const exportMutation = useMutation({
    mutationFn: () => ask(exportAppConfigs()),
    onSuccess: (bundle) => {
      const json = JSON.stringify(bundle, null, 2);
      const blob = new Blob([json], { type: "application/json" });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = "acasa-app-configs.json";
      document.body.append(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
      tell("storeExportCopied");
    },
  });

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
    <Page
      title="storeTitle"
      intro="storeIntro"
      action={
        isAdmin && (
          <div className="flex flex-wrap items-center gap-2">
            <Button
              look="outline"
              busy={exportMutation.isPending}
              onClick={() => exportMutation.mutate()}
            >
              <FormattedMessage id="storeExportButton" />
            </Button>
            <Button look="outline" onClick={() => setShowImport(true)}>
              <FormattedMessage id="storeImportButton" />
            </Button>
            <Button type="button" onClick={() => setShowCustom(true)}>
              <FormattedMessage id="storeCustomButton" />
            </Button>
          </div>
        )
      }
    >
      {exportMutation.error && <Problem>{say(exportMutation.error)}</Problem>}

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

      {showCustom && <CustomAppDialog onClose={() => setShowCustom(false)} />}
      {showImport && <ImportBundleDialog onClose={() => setShowImport(false)} />}
    </Page>
  );
}
