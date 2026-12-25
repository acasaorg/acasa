import { useMutation, useQueryClient } from "@tanstack/react-query";
import { type SubmitEvent, useId, useState } from "react";
import { FormattedMessage } from "react-intl";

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
import { Field, PasswordField } from "../../ui/field";
import { Problem } from "../../ui/form";

type Kind = "email" | "ntfy" | "webhook";
type Severity = "info" | "warning" | "critical";
type TlsMode = "starttls" | "tls" | "none";

const toKind = (v: string): Kind => (v === "ntfy" || v === "webhook" ? v : "email");
const toSeverity = (v: string): Severity => (v === "info" || v === "critical" ? v : "warning");
const toTlsMode = (v: string): TlsMode => (v === "tls" || v === "none" ? v : "starttls");

const selectClass = "min-h-12 w-full rounded-field border border-edge bg-card px-4 text-ink";

function destinationChanged(
  existing: NotificationChannel,
  draft: {
    host: string;
    port: number;
    tlsMode: TlsMode;
    username: string;
    server: string;
    url: string;
  },
): boolean {
  switch (existing.kind) {
    case "email": {
      const old = existing.config.email;
      if (!old) return true;
      const hostChanged = old.host.trim().toLowerCase() !== draft.host.trim().toLowerCase();
      const portChanged = old.port !== draft.port;
      const userChanged = (old.username ?? "").trim() !== draft.username.trim();
      const tlsDropped = (old.tls_mode ?? "starttls") !== "none" && draft.tlsMode === "none";
      return hostChanged || portChanged || userChanged || tlsDropped;
    }
    case "ntfy": {
      const old = existing.config.ntfy;
      if (!old) return true;
      return old.server.trim().replace(/\/+$/, "") !== draft.server.trim().replace(/\/+$/, "");
    }
    case "webhook": {
      const old = existing.config.webhook;
      if (!old) return true;
      return old.url.trim() !== draft.url.trim();
    }
    default:
      return false;
  }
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

  const [kind, setKind] = useState<Kind>(channel?.kind ?? "email");
  const [name, setName] = useState(channel?.name ?? "");
  const [enabled, setEnabled] = useState(channel?.enabled ?? true);
  const [minSeverity, setMinSeverity] = useState<Severity>(channel?.min_severity ?? "warning");
  const [language, setLanguage] = useState(channel?.config.language || "en");

  // Email fields
  const [host, setHost] = useState(channel?.config.email?.host ?? "");
  const [port, setPort] = useState(String(channel?.config.email?.port ?? 587));
  const [tlsMode, setTlsMode] = useState<TlsMode>(channel?.config.email?.tls_mode ?? "starttls");
  const [username, setUsername] = useState(channel?.config.email?.username ?? "");
  const [from, setFrom] = useState(channel?.config.email?.from ?? "");
  const [to, setTo] = useState((channel?.config.email?.to ?? []).join(", "));

  // ntfy fields
  const [server, setServer] = useState(channel?.config.ntfy?.server ?? "");
  const [topic, setTopic] = useState(channel?.config.ntfy?.topic ?? "");

  // webhook fields
  const [url, setUrl] = useState(channel?.config.webhook?.url ?? "");

  // Secret fields (never populated from the server)
  const [secret, setSecret] = useState("");
  const [clearSecret, setClearSecret] = useState(false);

  const parsedPort = Number.parseInt(port, 10);
  const needsSecretAgain =
    Boolean(channel?.has_secret) &&
    channel !== undefined &&
    destinationChanged(channel, {
      host,
      port: Number.isFinite(parsedPort) ? parsedPort : 0,
      tlsMode,
      username,
      server,
      url,
    });

  const buildConfig = (): NotificationChannelConfig => {
    const base: NotificationChannelConfig = kind === "webhook" ? {} : { language };
    if (kind === "email") {
      return {
        ...base,
        email: {
          host: host.trim(),
          port: Number.isFinite(parsedPort) ? parsedPort : 587,
          tls_mode: tlsMode,
          username: username.trim() || undefined,
          from: from.trim(),
          to: to
            .split(/[\n,]/)
            .map((s) => s.trim())
            .filter(Boolean),
        },
      };
    }
    if (kind === "ntfy") {
      return {
        ...base,
        ntfy: { server: server.trim(), topic: topic.trim() },
      };
    }
    return { webhook: { url: url.trim() } };
  };

  const { mutate, error, isPending } = useMutation({
    gcTime: 0, // can hold a secret
    mutationFn: async () => {
      const config = buildConfig();
      if (channel) {
        return ask(
          updateNotificationChannel({
            path: { id: channel.id },
            body: {
              name: name.trim(),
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
            name: name.trim(),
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
    mutate();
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
      <form className="grid gap-4" onSubmit={submit}>
        <Field
          name="name"
          label="nameLabel"
          autoComplete="off"
          value={name}
          onChange={(e) => setName(e.target.value)}
        />

        {!isEdit && (
          <div className="grid gap-1.5">
            <label htmlFor={kindId} className="font-semibold">
              <FormattedMessage id="channelKindLabel" />
            </label>
            <select
              id={kindId}
              className={selectClass}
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
            className={selectClass}
            value={minSeverity}
            onChange={(e) => setMinSeverity(toSeverity(e.target.value))}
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
              className={selectClass}
              value={language}
              onChange={(e) => setLanguage(e.target.value)}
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
          <>
            <Field
              name="host"
              label="channelHostLabel"
              autoComplete="off"
              value={host}
              onChange={(e) => setHost(e.target.value)}
            />
            <Field
              name="port"
              label="channelPortLabel"
              type="number"
              min={1}
              max={65535}
              value={port}
              onChange={(e) => setPort(e.target.value)}
            />
            <div className="grid gap-1.5">
              <label htmlFor={tlsId} className="font-semibold">
                <FormattedMessage id="channelTlsLabel" />
              </label>
              <select
                id={tlsId}
                className={selectClass}
                value={tlsMode}
                onChange={(e) => setTlsMode(toTlsMode(e.target.value))}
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
              value={username}
              onChange={(e) => setUsername(e.target.value)}
            />
            <Field
              name="from"
              label="channelFromLabel"
              type="email"
              autoComplete="off"
              value={from}
              onChange={(e) => setFrom(e.target.value)}
            />
            <Field
              name="to"
              label="channelToLabel"
              help="channelToHelp"
              autoComplete="off"
              value={to}
              onChange={(e) => setTo(e.target.value)}
            />
          </>
        )}

        {kind === "ntfy" && (
          <>
            <Field
              name="server"
              label="channelNtfyServerLabel"
              type="url"
              autoComplete="off"
              value={server}
              onChange={(e) => setServer(e.target.value)}
            />
            <Field
              name="topic"
              label="channelNtfyTopicLabel"
              autoComplete="off"
              value={topic}
              onChange={(e) => setTopic(e.target.value)}
            />
          </>
        )}

        {kind === "webhook" && (
          <Field
            name="url"
            label="channelWebhookUrlLabel"
            type="url"
            autoComplete="off"
            value={url}
            onChange={(e) => setUrl(e.target.value)}
          />
        )}

        {needsSecretAgain && (
          <p
            role="alert"
            className="rounded-field border border-edge bg-card p-3 text-sm text-problem"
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
            value={secret}
            onChange={(e) => setSecret(e.target.value)}
          />
        )}

        {channel?.has_secret && (
          <label className="flex min-h-11 items-center gap-3">
            <input
              type="checkbox"
              className="size-5 accent-act"
              checked={clearSecret}
              onChange={(e) => {
                setClearSecret(e.target.checked);
                if (e.target.checked) setSecret("");
              }}
            />
            <FormattedMessage id="channelSecretClear" />
          </label>
        )}

        <label className="flex min-h-11 items-center gap-3">
          <input
            type="checkbox"
            className="size-5 accent-act"
            checked={enabled}
            onChange={(e) => setEnabled(e.target.checked)}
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
