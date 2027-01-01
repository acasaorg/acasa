import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useRef, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import {
  deleteNotificationChannel,
  listNotificationChannels,
  type NotificationChannel,
  testNotificationChannel,
  updateNotificationChannel,
} from "../../api";
import { ask, notificationChannels } from "../../server";
import { useInside } from "../../shell/inside";
import { NotHere } from "../../shell/not-here";
import { Page } from "../../shell/page";
import { useProblemText } from "../../texts/problems";
import { Ago } from "../../ui/ago";
import { Button, buttonClass } from "../../ui/button";
import { StatusPill } from "../../ui/controls";
import { Cancel, Dialog } from "../../ui/dialog";
import { Problem } from "../../ui/form";
import { tell } from "../../ui/message";
import { Rows, RowsPlaceholder } from "../../ui/list";
import { focusTitle } from "../../ui/title";
import { useLost } from "../live/live";
import { ChannelFormDialog } from "./channel-form";
import { channelErrorText, severityTextId } from "./messages";
import { EmptyState } from "../../ui/states";

type Open = { what: "add" } | { what: "edit" | "delete"; channel: NotificationChannel };

type TestOutcome = { ok: true } | { ok: false; reason: string };

export function AlertChannels() {
  const { person } = useInside();
  return person.role === "admin" ? <ChannelList /> : <NotHere />;
}

function ChannelList() {
  const { live } = useInside();
  const lost = useLost(live);
  const { data, error, isFetching, refetch, dataUpdatedAt } = useQuery(notificationChannels);
  const say = useProblemText();
  const intl = useIntl();
  const [open, setOpen] = useState<Open>();

  return (
    <Page
      title="navAlertChannels"
      intro="channelsIntro"
      action={
        <Button type="button" onClick={() => setOpen({ what: "add" })}>
          <FormattedMessage id="channelAdd" />
        </Button>
      }
    >
      <Link to="/alerts" className={buttonClass("outline", "justify-self-start")}>
        <FormattedMessage id="channelsBackToInbox" />
      </Link>

      {error && (
        <>
          <Problem>{say(error)}</Problem>
          <Button look="quiet" busy={isFetching} onClick={() => void refetch()}>
            <FormattedMessage id="tryAgain" />
          </Button>
        </>
      )}
      {data && (lost || error) && (
        <p className="text-on-surface-variant">
          <FormattedMessage
            id="lastKnown"
            values={{ ago: <Ago since={new Date(dataUpdatedAt).toISOString()} /> }}
          />
        </p>
      )}
      {data && data.length === 0 && (
        <EmptyState icon="alerts" text={<FormattedMessage id="channelsNone" />} />
      )}
      {data && data.length > 0 && (
        <Rows>
          {data.map((ch) => (
            <ChannelRow
              key={ch.id}
              channel={ch}
              onEdit={() => setOpen({ what: "edit", channel: ch })}
              onDelete={() => setOpen({ what: "delete", channel: ch })}
            />
          ))}
        </Rows>
      )}
      {!data && !error && <RowsPlaceholder label={intl.formatMessage({ id: "channelsLoading" })} />}

      {open?.what === "add" && <ChannelFormDialog onClose={() => setOpen(undefined)} />}
      {open?.what === "edit" && (
        <ChannelFormDialog channel={open.channel} onClose={() => setOpen(undefined)} />
      )}
      {open?.what === "delete" && (
        <DeleteChannelDialog channel={open.channel} onClose={() => setOpen(undefined)} />
      )}
    </Page>
  );
}

function ChannelRow({
  channel,
  onEdit,
  onDelete,
}: {
  channel: NotificationChannel;
  onEdit: () => void;
  onDelete: () => void;
}) {
  const intl = useIntl();
  const queries = useQueryClient();
  const say = useProblemText();
  const [testOutcome, setTestOutcome] = useState<TestOutcome>();

  const toggle = useMutation({
    mutationFn: () =>
      ask(
        updateNotificationChannel({
          path: { id: channel.id },
          body: {
            name: channel.name,
            enabled: !channel.enabled,
            min_severity: channel.min_severity,
            config: channel.config,
          },
        }),
      ),
    onSettled: () => void queries.invalidateQueries({ queryKey: notificationChannels.queryKey }),
  });

  // Sending a test waits for the server and fetches the updated last_error_code on failure.
  const testSend = useMutation({
    mutationFn: () => ask(testNotificationChannel({ path: { id: channel.id } })),
    onMutate: () => setTestOutcome(undefined),
    onSuccess: () => {
      setTestOutcome({ ok: true });
      void queries.invalidateQueries({ queryKey: notificationChannels.queryKey });
    },
    onError: async (err) => {
      let reason = say(err);
      try {
        const fresh = await ask(listNotificationChannels());
        queries.setQueryData(notificationChannels.queryKey, fresh);
        const current = fresh.find((c) => c.id === channel.id);
        if (current?.last_error_code) {
          reason = channelErrorText(intl, current.last_error_code);
        }
      } catch {
        // Keep the direct API/offline error reason if the refresh also failed.
      }
      setTestOutcome({ ok: false, reason });
    },
  });

  const kindText =
    channel.kind === "email"
      ? "channelKindEmail"
      : channel.kind === "ntfy"
        ? "channelKindNtfy"
        : "channelKindWebhook";

  const destination =
    channel.kind === "email"
      ? `${channel.config.email?.host ?? ""}:${channel.config.email?.port ?? ""} → ${(channel.config.email?.to ?? []).join(", ")}`
      : channel.kind === "ntfy"
        ? `${channel.config.ntfy?.server ?? ""}/${channel.config.ntfy?.topic ?? ""}`
        : (channel.config.webhook?.host ?? "");

  return (
    <li className="grid gap-3 px-5 py-4">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <p id={channel.id} className="text-base font-medium wrap-anywhere">
          {channel.name}
        </p>
        <StatusPill>
          <FormattedMessage id={kindText} />
        </StatusPill>
        <StatusPill tone={channel.enabled ? "accent" : "neutral"}>
          <FormattedMessage id={channel.enabled ? "channelEnabled" : "channelDisabled"} />
        </StatusPill>
      </div>

      <p className="text-sm text-on-surface-variant wrap-anywhere">
        {destination}
        {" · "}
        <FormattedMessage id={severityTextId(channel.min_severity)} />
        {channel.kind !== "webhook" && (
          <>
            {" · "}
            <FormattedMessage
              id={
                channel.config.language === "ro"
                  ? "channelLanguageRomanian"
                  : "channelLanguageEnglish"
              }
            />
          </>
        )}
        {" · "}
        <FormattedMessage id={channel.has_secret ? "channelSecretStored" : "channelSecretNotSet"} />
      </p>

      <p className="text-sm text-on-surface-variant">
        {channel.last_sent_at ? (
          <FormattedMessage
            id="channelLastSent"
            values={{ ago: <Ago since={channel.last_sent_at} /> }}
          />
        ) : (
          <FormattedMessage id="channelNeverSent" />
        )}
      </p>

      {channel.last_error_code && (
        <p role="alert" className="text-sm font-medium text-problem">
          <FormattedMessage
            id="channelLastError"
            values={{ reason: channelErrorText(intl, channel.last_error_code) }}
          />
        </p>
      )}

      {toggle.error && <Problem>{say(toggle.error)}</Problem>}

      {testOutcome?.ok && (
        <output className="text-sm font-medium text-on-surface">
          <FormattedMessage id="channelTestSent" />
        </output>
      )}
      {testOutcome && !testOutcome.ok && (
        <p role="alert" className="text-sm font-medium text-problem">
          <FormattedMessage id="channelTestFailed" values={{ reason: testOutcome.reason }} />
        </p>
      )}

      <div className="flex flex-wrap gap-2">
        <Button
          look="quiet"
          busy={testSend.isPending}
          aria-describedby={channel.id}
          onClick={() => !testSend.isPending && testSend.mutate()}
        >
          <FormattedMessage id="channelTest" />
        </Button>
        <Button look="quiet" aria-describedby={channel.id} onClick={onEdit}>
          <FormattedMessage id="channelEdit" />
        </Button>
        <Button
          look="quiet"
          busy={toggle.isPending}
          aria-describedby={channel.id}
          onClick={() => !toggle.isPending && toggle.mutate()}
        >
          <FormattedMessage id={channel.enabled ? "channelTurnOff" : "channelTurnOn"} />
        </Button>
        <Button look="quiet" aria-describedby={channel.id} onClick={onDelete}>
          <FormattedMessage id="alertsDelete" />
        </Button>
      </div>
    </li>
  );
}

function DeleteChannelDialog({
  channel,
  onClose,
}: {
  channel: NotificationChannel;
  onClose: () => void;
}) {
  const queries = useQueryClient();
  const say = useProblemText();
  const isGone = useRef(false);
  const { mutate, error, isPending } = useMutation({
    mutationFn: () => ask(deleteNotificationChannel({ path: { id: channel.id } })),
    onSuccess: () => {
      isGone.current = true;
      onClose();
      tell("somethingDeleted", { name: channel.name });
    },
    onSettled: () => void queries.invalidateQueries({ queryKey: notificationChannels.queryKey }),
  });

  return (
    <Dialog
      title={<FormattedMessage id="channelDeleteTitle" values={{ name: channel.name }} />}
      text={<FormattedMessage id="channelDeleteText" />}
      onClose={onClose}
      focusAfter={() => (isGone.current ? focusTitle() : null)}
    >
      {error && <Problem>{say(error)}</Problem>}
      <div className="flex flex-wrap justify-end gap-3">
        <Cancel />
        <Button look="danger" busy={isPending} onClick={() => !isPending && mutate()}>
          <FormattedMessage id="alertsDelete" />
        </Button>
      </div>
    </Dialog>
  );
}
