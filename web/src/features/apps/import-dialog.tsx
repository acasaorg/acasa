import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useId, useState } from "react";
import { FormattedMessage } from "react-intl";

import { type ExportAppConfigsBody, importAppConfigs } from "../../api";
import { appsList, ask, Refused } from "../../server";
import { storeApps } from "./queries";
import { useProblemText } from "../../texts/problems";
import { Button } from "../../ui/button";
import { Cancel, Dialog } from "../../ui/dialog";
import { fieldClass } from "../../ui/field";
import { Problem } from "../../ui/form";

function parseBundle(text: string): ExportAppConfigsBody | null {
  try {
    const parsed: unknown = JSON.parse(text);
    if (
      typeof parsed === "object" &&
      parsed !== null &&
      "format" in parsed &&
      typeof parsed.format === "string" &&
      "apps" in parsed &&
      Array.isArray(parsed.apps)
    ) {
      return {
        format: parsed.format,
        exported_at:
          "exported_at" in parsed && typeof parsed.exported_at === "string"
            ? parsed.exported_at
            : "",
        apps: parsed.apps,
      };
    }
    return null;
  } catch {
    return null;
  }
}

/** Dialog to import a previously exported JSON bundle of app .env and Compose stacks. */
export function ImportBundleDialog({ onClose }: { onClose: () => void }) {
  const queries = useQueryClient();
  const say = useProblemText();
  const textareaId = useId();
  const [raw, setRaw] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const [parseError, setParseError] = useState<Error | null>(null);
  const [importedCount, setImportedCount] = useState<number | null>(null);

  const importMutation = useMutation({
    mutationFn: (payload: { bundle: ExportAppConfigsBody; confirm_capabilities: boolean }) =>
      ask(importAppConfigs({ body: payload })),
    onSuccess: async (res) => {
      setImportedCount(res.imported);
      await Promise.all([
        queries.invalidateQueries({ queryKey: storeApps.queryKey }),
        queries.invalidateQueries({ queryKey: appsList.queryKey }),
      ]);
    },
  });

  const needsConfirm =
    importMutation.error instanceof Refused &&
    importMutation.error.code === "capabilities_confirmation_required";

  const onFilePick = async (event: React.ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    if (!file) return;
    const text = await file.text();
    setRaw(text);
    setParseError(null);
    setImportedCount(null);
  };

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (importMutation.isPending) return;
    const bundle = parseBundle(raw);
    if (!bundle) {
      setParseError(new Refused("invalid_import_bundle"));
      return;
    }
    setParseError(null);
    importMutation.mutate({ bundle, confirm_capabilities: confirmed });
  };

  const activeError = parseError ?? importMutation.error;

  return (
    <Dialog
      title={<FormattedMessage id="storeImportTitle" />}
      text={<FormattedMessage id="storeImportIntro" />}
      onClose={onClose}
    >
      <form className="grid gap-4" onSubmit={submit}>
        <input
          type="file"
          accept=".json,application/json"
          onChange={(event) => void onFilePick(event)}
          className="text-sm text-on-surface-variant file:mr-3 file:rounded-full file:min-h-11 file:border-0 file:bg-surface-container-highest file:px-5.5 file:font-medium file:text-on-surface"
        />

        <textarea
          id={textareaId}
          aria-label="JSON"
          value={raw}
          onChange={(event) => {
            setRaw(event.target.value);
            setParseError(null);
          }}
          rows={7}
          spellCheck={false}
          placeholder='{"format":"acasa-app-configs/v1","apps":[...]}'
          className={`${fieldClass} py-3 font-mono text-sm`}
        />

        {needsConfirm && (
          <label className="flex min-h-11 cursor-pointer items-center gap-3 text-sm font-medium text-on-surface">
            <input
              type="checkbox"
              className="size-5 shrink-0 accent-primary"
              checked={confirmed}
              onChange={(event) => setConfirmed(event.target.checked)}
            />
            <span>
              <FormattedMessage id="storeComposeConfirmCheck" />
            </span>
          </label>
        )}

        {activeError && <Problem>{say(activeError)}</Problem>}

        {importedCount !== null && (
          <output className="text-sm font-medium text-on-surface">
            <FormattedMessage id="storeImportDone" values={{ count: importedCount }} />
          </output>
        )}

        <div className="flex flex-wrap justify-end gap-2 pt-1">
          <Cancel />
          <Button busy={importMutation.isPending}>
            <FormattedMessage id="storeImportAction" />
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
