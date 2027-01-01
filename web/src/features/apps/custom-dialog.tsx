import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useId, useRef, useState } from "react";
import { FormattedMessage } from "react-intl";

import {
  type CapabilityReportBody,
  type ComposeFileBody,
  createCustomApp,
  inspectAppCompose,
} from "../../api";
import { appsList, ask, Refused } from "../../server";
import { storeApps } from "./queries";
import { useProblemText } from "../../texts/problems";
import { Button } from "../../ui/button";
import { Chip } from "../../ui/controls";
import { Cancel, Dialog } from "../../ui/dialog";
import { fieldClass } from "../../ui/field";
import { Problem } from "../../ui/form";
import { CapabilitySummary } from "./shared";

const STARTER_COMPOSE = `services:
  app:
    image: nginx:alpine
    restart: unless-stopped
    ports:
      - "8080:80"
`;

const PR_CONTRIBUTE_URL = "https://github.com/acasaorg/acasa-apps/blob/main/docs/adding-an-app.md";

/** Dialog for installing a standalone custom Docker Compose app with a friendly community PR callout. */
export function CustomAppDialog({ onClose }: { onClose: () => void }) {
  const queries = useQueryClient();
  const navigate = useNavigate();
  const say = useProblemText();

  const idInputId = useId();
  const nameInputId = useId();
  const repoInputId = useId();
  const composeInputId = useId();
  const envInputId = useId();

  const [files, setFiles] = useState<ComposeFileBody[]>([
    { name: "compose.yaml", content: STARTER_COMPOSE },
  ]);
  const [activeFile, setActiveFile] = useState("compose.yaml");
  const [envText, setEnvText] = useState("");
  const [report, setReport] = useState<CapabilityReportBody | null>(null);
  const [confirmed, setConfirmed] = useState(false);
  const composeRef = useRef<HTMLTextAreaElement>(null);
  const envRef = useRef<HTMLTextAreaElement>(null);

  const currentFile: ComposeFileBody = files.find((f) => f.name === activeFile) ??
    files[0] ?? { name: "compose.yaml", content: STARTER_COMPOSE };

  const snapshotFiles = (): ComposeFileBody[] => {
    const live = composeRef.current?.value;
    if (live === undefined) return files;
    return files.map((f) => (f.name === currentFile.name ? { ...f, content: live } : f));
  };

  const flushCurrent = () => {
    const live = composeRef.current?.value;
    if (live === undefined) return;
    setFiles((prev) =>
      prev.map((f) => (f.name === currentFile.name ? { ...f, content: live } : f)),
    );
  };

  const switchFile = (nextName: string) => {
    flushCurrent();
    setActiveFile(nextName);
  };

  const inspectMutation = useMutation({
    mutationFn: (payload: { compose_files: ComposeFileBody[]; env_text: string }) =>
      ask(
        inspectAppCompose({
          path: { id: "custom-preview" },
          body: payload,
        }),
      ),
    onSuccess: (data) => {
      setReport(data);
    },
  });

  const createMutation = useMutation({
    mutationFn: (payload: {
      id: string;
      name: string;
      github_repo: string;
      compose_files: ComposeFileBody[];
      env_text: string;
      confirm_capabilities: boolean;
    }) => ask(createCustomApp({ body: payload })),
    onSuccess: async (_, payload) => {
      await Promise.all([
        queries.invalidateQueries({ queryKey: storeApps.queryKey }),
        queries.invalidateQueries({ queryKey: appsList.queryKey }),
      ]);
      onClose();
      void navigate({ to: "/apps/$id", params: { id: payload.id } });
    },
  });

  const addOverrideFile = () => {
    const nextFiles = snapshotFiles();
    const hasDefault = nextFiles.some((f) => f.name === "compose.override.yaml");
    let nextName = "compose.override.yaml";
    if (hasDefault) {
      let n = 2;
      while (nextFiles.some((f) => f.name === `compose.extra-${n}.yaml`)) n++;
      nextName = `compose.extra-${n}.yaml`;
    }
    setFiles([...nextFiles, { name: nextName, content: "services:\n  app:\n" }]);
    setActiveFile(nextName);
  };

  const removeFile = (name: string) => {
    if (name === "compose.yaml") return;
    const next = snapshotFiles().filter((f) => f.name !== name);
    setFiles(next);
    if (activeFile === name) setActiveFile("compose.yaml");
  };

  const needsConfirm =
    createMutation.error instanceof Refused &&
    createMutation.error.code === "capabilities_confirmation_required";

  const activeError = createMutation.error ?? inspectMutation.error;

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (createMutation.isPending) return;
    const data = new FormData(event.currentTarget);
    const readText = (key: string) => {
      const value = data.get(key);
      return typeof value === "string" ? value.trim() : "";
    };
    const id = readText("id").toLowerCase();
    const name = readText("name");
    const github_repo = readText("github_repo");
    createMutation.mutate({
      id,
      name,
      github_repo,
      compose_files: snapshotFiles(),
      env_text: envRef.current?.value ?? envText,
      confirm_capabilities: confirmed,
    });
  };

  return (
    <Dialog title={<FormattedMessage id="storeCustomTitle" />} onClose={onClose}>
      <div className="bg-surface-container-high grid gap-2 rounded-tile p-3.5 text-sm">
        <p className="text-on-surface">
          <FormattedMessage id="storeCustomPrCallout" />
        </p>
        <a
          href={PR_CONTRIBUTE_URL}
          target="_blank"
          rel="noreferrer"
          className="inline-flex w-fit items-center gap-1 text-sm font-medium text-primary underline-offset-4 hover:underline"
        >
          <FormattedMessage id="storeCustomPrLink" />
        </a>
      </div>

      <form className="grid gap-4" onSubmit={submit}>
        <div className="grid gap-1.5">
          <label htmlFor={idInputId} className="text-sm font-semibold">
            <FormattedMessage id="storeCustomIdLabel" />
          </label>
          <input
            id={idInputId}
            name="id"
            required
            pattern="[a-z0-9][a-z0-9-]{0,62}"
            placeholder="my-app"
            autoCapitalize="none"
            spellCheck={false}
            className={`${fieldClass} font-mono`}
          />
          <p className="text-sm text-on-surface-variant">
            <FormattedMessage id="storeCustomIdHelp" />
          </p>
        </div>

        <div className="grid gap-1.5">
          <label htmlFor={nameInputId} className="text-sm font-semibold">
            <FormattedMessage id="storeCustomNameLabel" />
          </label>
          <input id={nameInputId} name="name" placeholder="My App" className={fieldClass} />
        </div>

        <div className="grid gap-1.5">
          <label htmlFor={repoInputId} className="text-sm font-semibold">
            <FormattedMessage id="storeCustomRepoLabel" />
          </label>
          <input
            id={repoInputId}
            name="github_repo"
            type="url"
            placeholder="https://github.com/owner/repo"
            className={fieldClass}
          />
        </div>

        <div className="grid gap-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <label htmlFor={composeInputId} className="text-sm font-semibold">
              <FormattedMessage id="storeTabCompose" />
            </label>
            <div className="flex flex-wrap gap-1.5">
              <Button look="quiet" onClick={addOverrideFile}>
                <FormattedMessage id="storeComposeAddOverride" />
              </Button>
              {currentFile.name !== "compose.yaml" && (
                <Button
                  look="quiet"
                  onClick={() => removeFile(currentFile.name)}
                  className="text-problem"
                >
                  <FormattedMessage id="storeComposeRemoveFile" />
                </Button>
              )}
            </div>
          </div>

          <div className="flex flex-wrap gap-1.5">
            {files.map((file) => (
              <Chip
                key={file.name}
                isOn={file.name === currentFile.name}
                onClick={() => switchFile(file.name)}
              >
                {file.name}
              </Chip>
            ))}
          </div>

          <textarea
            key={currentFile.name}
            ref={composeRef}
            id={composeInputId}
            defaultValue={currentFile.content}
            onBlur={flushCurrent}
            onChange={() => setConfirmed(false)}
            rows={7}
            spellCheck={false}
            className={`${fieldClass} py-3 font-mono text-sm`}
          />

          <div className="flex items-center justify-end">
            <Button
              look="quiet"
              busy={inspectMutation.isPending}
              onClick={() =>
                inspectMutation.mutate({
                  compose_files: snapshotFiles(),
                  env_text: envRef.current?.value ?? envText,
                })
              }
            >
              <FormattedMessage id="storeComposeInspect" />
            </Button>
          </div>
        </div>

        <div className="grid gap-1.5">
          <label htmlFor={envInputId} className="text-sm font-semibold">
            <FormattedMessage id="storeTabEnv" />
          </label>
          <textarea
            ref={envRef}
            id={envInputId}
            value={envText}
            onChange={(event) => setEnvText(event.target.value)}
            rows={3}
            placeholder="TZ=UTC"
            spellCheck={false}
            className={`${fieldClass} py-3 font-mono text-sm`}
          />
        </div>

        <CapabilitySummary
          report={report}
          confirmed={confirmed}
          onConfirmChange={setConfirmed}
          requireConfirm={needsConfirm}
        />

        {activeError && <Problem>{say(activeError)}</Problem>}

        <div className="flex flex-wrap justify-end gap-2 pt-1">
          <Cancel />
          <Button busy={createMutation.isPending}>
            <FormattedMessage id="storeCustomCreate" />
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
