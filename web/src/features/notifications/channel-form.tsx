import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, type SubmitEvent, useId, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import {
  createNotificationChannel,
  type NotificationChannel,
  type NotificationChannelConfig,
  updateNotificationChannel,
} from "../../api";
import { ask, notificationChannels } from "../../server";
import { useProblemText } from "../../texts/problems";
import type { TextId } from "../../texts/texts";
import { Button } from "../../ui/button";
import { Cancel, Dialog } from "../../ui/dialog";
import { Field, fieldClass, PasswordField } from "../../ui/field";
import { Problem } from "../../ui/form";

type Kind = "email" | "ntfy" | "webhook";
type Severity = "info" | "warning" | "critical";
type TlsMode = "starttls" | "tls" | "none";

const toKind = (v: string): Kind => (v === "ntfy" || v === "webhook" ? v : "email");
const toSeverity = (v: string): Severity => (v === "info" || v === "critical" ? v : "warning");
const toTlsMode = (v: string): TlsMode => (v === "tls" || v === "none" ? v : "starttls");

const field = (data: FormData, key: string): string => {
  const value = data.get(key);
  return typeof value === "string" ? value : "";
};

function destinationChanged(existing: NotificationChannel, data: FormData): boolean {
  switch (existing.kind) {
    case "email": {
      const old = existing.config.email;
      if (!old) return true;
      const host = field(data, "host").trim().toLowerCase();
      const port = Number.parseInt(field(data, "port"), 10);
      const username = field(data, "username").trim();
      const tlsMode = toTlsMode(field(data, "tls_mode"));
      const hostChanged = old.host.trim().toLowerCase() !== host;
      const portChanged = old.port !== (Number.isFinite(port) ? port : 0);
      const userChanged = (old.username ?? "").trim() !== username;
      const tlsDropped = (old.tls_mode ?? "starttls") !== "none" && tlsMode === "none";
      return hostChanged || portChanged || userChanged || tlsDropped;
    }
    case "ntfy": {
      const old = existing.config.ntfy;
      if (!old) return true;
      return (
        old.server.trim().replace(/\/+$/, "") !== field(data, "server").trim().replace(/\/+$/, "")
      );
    }
    case "webhook": {
      // The server never shows the stored address. Empty keeps it.
      return field(data, "url").trim() !== "";
    }
    default:
      return false;
  }
}

function buildConfig(kind: Kind, data: FormData): NotificationChannelConfig {
  const language = field(data, "language") || "en";
  const base: NotificationChannelConfig = kind === "webhook" ? {} : { language };
  if (kind === "email") {
    const port = Number.parseInt(field(data, "port"), 10);
    return {
      ...base,
      email: {
        host: field(data, "host").trim(),
        port: Number.isFinite(port) ? port : 587,
        tls_mode: toTlsMode(field(data, "tls_mode")),
        username: field(data, "username").trim() || undefined,
        from: field(data, "from").trim(),
        to: field(data, "to")
          .split(/[\n,]/)
          .map((s) => s.trim())
          .filter(Boolean),
      },
    };
  }
  if (kind === "ntfy") {
    return {
      ...base,
      ntfy: { server: field(data, "server").trim(), topic: field(data, "topic").trim() },
    };
  }
  return { webhook: { url: field(data, "url").trim() } };
}

export function ChannelFormDialog({
  channel,
  onClose,
}: {
  channel?: NotificationChannel;
  onClose: () => void;
}) {
  const isEdit = Boolean(channel);
  const queries = useQueryClient();
  const say = useProblemText();
  const language = useIntl().locale === "ro" ? "ro" : "en";

  const [kind, setKind] = useState<Kind>(channel?.kind ?? "email");
  const [clearSecret, setClearSecret] = useState(false);
  const [needsSecretAgain, setNeedsSecretAgain] = useState(false);

  const checkDestination = (event: FormEvent<HTMLFormElement>) => {
    if (!channel?.has_secret) return;
    setNeedsSecretAgain(destinationChanged(channel, new FormData(event.currentTarget)));
  };

  const { mutate, error, isPending } = useMutation({
    gcTime: 0, // can hold a secret
    mutationFn: async (data: FormData) => {
      const name = field(data, "name").trim();
      const enabled = data.get("enabled") === "on";
      const minSeverity = toSeverity(field(data, "min_severity"));
      const secret = field(data, "secret");
      const config = buildConfig(kind, data);
      if (channel) {
        return ask(
          updateNotificationChannel({
            path: { id: channel.id },
            body: {
              name,
              enabled,
              min_severity: minSeverity,
              config,
              ...(clearSecret ? { clear_secret: true } : secret ? { secret } : {}),
            },
          }),
        );
      }
      return ask(
        createNotificationChannel({
          body: {
            kind,
            name,
            enabled,
            min_severity: minSeverity,
            config,
            ...(secret ? { secret } : {}),
          },
        }),
      );
    },
    onSuccess: () => onClose(),
    onSettled: () => void queries.invalidateQueries({ queryKey: notificationChannels.queryKey }),
  });

  const submit = (event: SubmitEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (isPending) return;
    mutate(new FormData(event.currentTarget));
  };

  const secretLabel: TextId =
    kind === "email"
      ? "channelSecretEmailLabel"
      : kind === "ntfy"
        ? "channelSecretNtfyLabel"
        : "channelSecretWebhookLabel";

  const kindId = useId();
  const sevId = useId();
  const langId = useId();
  const tlsId = useId();

  return (
    <Dialog
      title={
        channel ? (
          <FormattedMessage id="channelEditTitle" values={{ name: channel.name }} />
        ) : (
          <FormattedMessage id="channelAdd" />
        )
      }
      text={channel ? undefined : <FormattedMessage id="channelAddText" />}
      onClose={onClose}
    >
      <form
        className="grid gap-4"
        onInput={checkDestination}
        onChange={checkDestination}
        onSubmit={submit}
      >
        <Field
          name="name"
          label="nameLabel"
          autoComplete="off"
          defaultValue={channel?.name ?? ""}
        />

        {!isEdit && (
          <div className="grid gap-1.5">
            <label htmlFor={kindId} className="font-semibold">
              <FormattedMessage id="channelKindLabel" />
            </label>
            <select
              id={kindId}
              name="kind"
              className={fieldClass}
              value={kind}
              onChange={(e) => setKind(toKind(e.target.value))}
            >
              <option value="email">
                <FormattedMessage id="channelKindEmail" />
              </option>
              <option value="ntfy">
                <FormattedMessage id="channelKindNtfy" />
              </option>
              <option value="webhook">
                <FormattedMessage id="channelKindWebhook" />
              </option>
            </select>
          </div>
        )}

        <div className="grid gap-1.5">
          <label htmlFor={sevId} className="font-semibold">
            <FormattedMessage id="channelMinSeverityLabel" />
          </label>
          <select
            id={sevId}
            name="min_severity"
            className={fieldClass}
            defaultValue={channel?.min_severity ?? "warning"}
          >
            <option value="info">
              <FormattedMessage id="alertSeverityInfo" />
            </option>
            <option value="warning">
              <FormattedMessage id="alertSeverityWarning" />
            </option>
            <option value="critical">
              <FormattedMessage id="alertSeverityCritical" />
            </option>
          </select>
        </div>

        {kind !== "webhook" && (
          <div className="grid gap-1.5">
            <label htmlFor={langId} className="font-semibold">
              <FormattedMessage id="channelLanguageLabel" />
            </label>
            <select
              id={langId}
              name="language"
              className={fieldClass}
              defaultValue={channel ? channel.config.language || "en" : language}
            >
              <option value="en">
                <FormattedMessage id="channelLanguageEnglish" />
              </option>
              <option value="ro">
                <FormattedMessage id="channelLanguageRomanian" />
              </option>
            </select>
          </div>
        )}

        {kind === "email" && (
          <div key="email" className="grid gap-4">
            <Field
              name="host"
              label="channelHostLabel"
              autoComplete="off"
              defaultValue={channel?.config.email?.host ?? ""}
            />
            <Field
              name="port"
              label="channelPortLabel"
              type="text"
              inputMode="numeric"
              pattern="[0-9]*"
              autoComplete="off"
              defaultValue={String(channel?.config.email?.port ?? 587)}
            />
            <div className="grid gap-1.5">
              <label htmlFor={tlsId} className="font-semibold">
                <FormattedMessage id="channelTlsLabel" />
              </label>
              <select
                id={tlsId}
                name="tls_mode"
                className={fieldClass}
                defaultValue={channel?.config.email?.tls_mode ?? "starttls"}
              >
                <option value="starttls">
                  <FormattedMessage id="channelTlsStarttls" />
                </option>
                <option value="tls">
                  <FormattedMessage id="channelTlsTls" />
                </option>
                <option value="none">
                  <FormattedMessage id="channelTlsNone" />
                </option>
              </select>
            </div>
            <Field
              name="username"
              label="channelUsernameLabel"
              required={false}
              autoComplete="off"
              defaultValue={channel?.config.email?.username ?? ""}
            />
            <Field
              name="from"
              label="channelFromLabel"
              type="email"
              autoComplete="off"
              defaultValue={channel?.config.email?.from ?? ""}
            />
            <Field
              name="to"
              label="channelToLabel"
              help="channelToHelp"
              autoComplete="off"
              defaultValue={(channel?.config.email?.to ?? []).join(", ")}
            />
          </div>
        )}

        {kind === "ntfy" && (
          <div key="ntfy" className="grid gap-4">
            <Field
              name="server"
              label="channelNtfyServerLabel"
              type="url"
              autoComplete="off"
              defaultValue={channel?.config.ntfy?.server ?? ""}
            />
            <Field
              name="topic"
              label="channelNtfyTopicLabel"
              autoComplete="off"
              defaultValue={channel?.config.ntfy?.topic ?? ""}
            />
          </div>
        )}

        {kind === "webhook" && (
          <div key="webhook" className="grid gap-4">
            <Field
              name="url"
              label="channelWebhookUrlLabel"
              type="url"
              autoComplete="off"
              required={!isEdit}
              {...(isEdit && {
                help: "channelWebhookUrlKeepHelp",
                placeholder: channel?.config.webhook?.host,
              })}
            />
          </div>
        )}

        {needsSecretAgain && (
          <p
            role="alert"
            className="rounded-field border border-outline bg-surface-container-high p-3 text-sm text-problem"
          >
            <FormattedMessage id="channelSecretDestinationHelp" />
          </p>
        )}

        {!clearSecret && (
          <PasswordField
            name="secret"
            label={secretLabel}
            help={channel?.has_secret && !needsSecretAgain ? "channelSecretKeepHelp" : undefined}
            required={needsSecretAgain}
            autoComplete="new-password"
          />
        )}

        {channel?.has_secret && (
          <label className="flex min-h-11 items-center gap-3">
            <input
              type="checkbox"
              className="size-5 accent-primary"
              checked={clearSecret}
              onChange={(e) => setClearSecret(e.target.checked)}
            />
            <FormattedMessage id="channelSecretClear" />
          </label>
        )}

        <label className="flex min-h-11 items-center gap-3">
          <input
            type="checkbox"
            name="enabled"
            className="size-5 accent-primary"
            defaultChecked={channel?.enabled ?? true}
          />
          <FormattedMessage id="channelEnabled" />
        </label>

        {error && <Problem>{say(error)}</Problem>}

        <div className="flex flex-wrap justify-end gap-3">
          <Cancel />
          <Button busy={isPending}>
            <FormattedMessage id={isEdit ? "save" : "add"} />
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
