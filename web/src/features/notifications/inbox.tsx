import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useRef, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import {
  type Alert,
  type AlertList,
  deleteAlert,
  listAlertDeliveries,
  markAlertRead,
  markAllAlertsRead,
} from "../../api";
import { ALERT_LIST_LIMIT, alerts, ask, notificationChannels } from "../../server";
import { useInside } from "../../shell/inside";
import { Page } from "../../shell/page";
import { useProblemText } from "../../texts/problems";
import { Ago } from "../../ui/ago";
import { Button } from "../../ui/button";
import { Cancel, Dialog } from "../../ui/dialog";
import { Problem } from "../../ui/form";
import { focusTitle } from "../../ui/title";
import { useLost } from "../live/live";
import { channelErrorText, formatAlert, severityTextId } from "./messages";

export function AlertsInbox() {
  const { person, live } = useInside();
  const isAdmin = person.role === "admin";
  const lost = useLost(live);
  const queries = useQueryClient();
  const say = useProblemText();
  const { data, error, isFetching, refetch, dataUpdatedAt } = useQuery(alerts);
  const { data: channels } = useQuery({ ...notificationChannels, enabled: isAdmin });

  const [actionError, setActionError] = useState<Error | null>(null);
  const [confirmDelete, setConfirmDelete] = useState<Alert | null>(null);
  const [openDeliveries, setOpenDeliveries] = useState<Record<string, boolean>>({});

  // Optimistic single mark-as-read; rolls back cleanly on error.
  const markOne = useMutation({
    mutationFn: (id: string) => ask(markAlertRead({ path: { id } })),
    onMutate: async (id) => {
      setActionError(null);
      await queries.cancelQueries({ queryKey: alerts.queryKey });
      const previous = queries.getQueryData<AlertList>(alerts.queryKey);
      if (previous) {
        const now = new Date().toISOString();
        let dec = 0;
        const nextAlerts = previous.alerts.map((a) => {
          if (a.id === id && !a.read_at) {
            dec = 1;
            return { ...a, read_at: now };
          }
          return a;
        });
        queries.setQueryData<AlertList>(alerts.queryKey, {
          alerts: nextAlerts,
          unread: Math.max(0, previous.unread - dec),
        });
      }
      return { previous };
    },
    onError: (err, _id, ctx) => {
      if (ctx?.previous) queries.setQueryData(alerts.queryKey, ctx.previous);
      setActionError(err instanceof Error ? err : new Error("failed"));
    },
    onSettled: () => void queries.invalidateQueries({ queryKey: alerts.queryKey }),
  });

  // Optimistic mark-all-as-read; rolls back cleanly on error.
  const markAll = useMutation({
    mutationFn: () => ask(markAllAlertsRead()),
    onMutate: async () => {
      setActionError(null);
      await queries.cancelQueries({ queryKey: alerts.queryKey });
      const previous = queries.getQueryData<AlertList>(alerts.queryKey);
      if (previous) {
        const now = new Date().toISOString();
        queries.setQueryData<AlertList>(alerts.queryKey, {
          alerts: previous.alerts.map((a) => (a.read_at ? a : { ...a, read_at: now })),
          unread: 0,
        });
      }
      return { previous };
    },
    onError: (err, _vars, ctx) => {
      if (ctx?.previous) queries.setQueryData(alerts.queryKey, ctx.previous);
      setActionError(err instanceof Error ? err : new Error("failed"));
    },
    onSettled: () => void queries.invalidateQueries({ queryKey: alerts.queryKey }),
  });

  const channelNames = new Map((channels ?? []).map((c) => [c.id, c.name]));

  return (
    <Page title="navAlerts" intro="alertsIntro">
      <section className="grid justify-items-start gap-5">
        <div className="flex w-full flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-3">
            {data && data.unread > 0 && (
              <Button look="quiet" busy={markAll.isPending} onClick={() => markAll.mutate()}>
                <FormattedMessage id="alertsMarkAllRead" />
              </Button>
            )}
          </div>
          {isAdmin && (
            <Link
              to="/alerts/channels"
              className="inline-flex min-h-11 items-center rounded-full bg-card px-4 font-medium text-ink hover:underline"
            >
              <FormattedMessage id="channelsManageLink" />
            </Link>
          )}
        </div>

        {error && (
          <>
            <Problem>{say(error)}</Problem>
            <Button look="quiet" busy={isFetching} onClick={() => void refetch()}>
              <FormattedMessage id="tryAgain" />
            </Button>
          </>
        )}
        {actionError && <Problem>{say(actionError)}</Problem>}
        {data && (lost || error) && (
          <p className="text-soft">
            <FormattedMessage
              id="lastKnown"
              values={{ ago: <Ago since={new Date(dataUpdatedAt).toISOString()} /> }}
            />
          </p>
        )}
        {data && data.alerts.length >= ALERT_LIST_LIMIT && (
          <p className="w-full rounded-field border border-line bg-card px-4 py-3 text-sm text-ink">
            <FormattedMessage id="alertsLimitNotice" values={{ count: data.alerts.length }} />
          </p>
        )}
        {data && data.alerts.length === 0 && (
          <p className="text-soft">
            <FormattedMessage id="alertsNone" />
          </p>
        )}
        {data && data.alerts.length > 0 && (
          <ul className="w-full">
            {data.alerts.map((alert) => (
              <AlertRow
                key={alert.id}
                alert={alert}
                isAdmin={isAdmin}
                channelNames={channelNames}
                showDeliveries={Boolean(openDeliveries[alert.id])}
                onToggleDeliveries={() =>
                  setOpenDeliveries((prev) => ({ ...prev, [alert.id]: !prev[alert.id] }))
                }
                onMarkRead={() => markOne.mutate(alert.id)}
                onDelete={() => setConfirmDelete(alert)}
              />
            ))}
          </ul>
        )}
        {!data && !error && <Placeholder />}
      </section>
      {confirmDelete && (
        <DeleteAlertDialog alert={confirmDelete} onClose={() => setConfirmDelete(null)} />
      )}
    </Page>
  );
}

function AlertRow({
  alert,
  isAdmin,
  channelNames,
  showDeliveries,
  onToggleDeliveries,
  onMarkRead,
  onDelete,
}: {
  alert: Alert;
  isAdmin: boolean;
  channelNames: Map<string, string>;
  showDeliveries: boolean;
  onToggleDeliveries: () => void;
  onMarkRead: () => void;
  onDelete: () => void;
}) {
  const intl = useIntl();
  const isUnread = !alert.read_at;
  const { title, body } = formatAlert(intl, alert);

  return (
    <li
      className={`grid gap-3 border-b border-line py-5 ${isUnread ? "border-l-4 border-l-act pl-4" : "pl-5"}`}
    >
      <div className="flex flex-wrap items-center gap-2 text-sm">
        <SeverityBadge severity={alert.severity} />
        <span
          className={`rounded-full px-2.5 py-0.5 font-medium ${isUnread ? "bg-act text-on-act" : "bg-card text-soft"}`}
        >
          <FormattedMessage id={isUnread ? "alertsUnread" : "alertsRead"} />
        </span>
        <span className="text-soft">
          <Ago since={alert.created_at} />
        </span>
      </div>
      <div className="grid gap-1">
        <p
          id={alert.id}
          className={`text-lg wrap-anywhere ${isUnread ? "font-bold" : "font-medium"}`}
        >
          {title}
        </p>
        <p className="max-w-[70ch] text-soft wrap-anywhere">{body}</p>
      </div>
      <div className="flex flex-wrap gap-2">
        {isUnread && (
          <Button look="quiet" aria-describedby={alert.id} onClick={onMarkRead}>
            <FormattedMessage id="alertsMarkRead" />
          </Button>
        )}
        {isAdmin && (
          <Button
            look="quiet"
            aria-expanded={showDeliveries}
            aria-describedby={alert.id}
            onClick={onToggleDeliveries}
          >
            <FormattedMessage
              id={showDeliveries ? "alertsHideDeliveries" : "alertsShowDeliveries"}
            />
          </Button>
        )}
        <Button look="quiet" aria-describedby={alert.id} onClick={onDelete}>
          <FormattedMessage id="alertsDelete" />
        </Button>
      </div>
      {isAdmin && showDeliveries && (
        <DeliveriesPanel alertId={alert.id} channelNames={channelNames} />
      )}
    </li>
  );
}

/** Severity badge that always communicates urgency with symbol + text, never colour alone. */
function SeverityBadge({ severity }: { severity: string }) {
  const symbol = severity === "critical" ? "!" : severity === "warning" ? "▲" : "i";
  const style =
    severity === "critical"
      ? "bg-warn text-on-wall"
      : severity === "warning"
        ? "border border-edge bg-card text-ink"
        : "bg-card text-soft";
  return (
    <span
      className={`inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 font-semibold ${style}`}
    >
      <span aria-hidden="true" className="font-mono text-xs">
        {symbol}
      </span>
      <FormattedMessage id={severityTextId(severity)} />
    </span>
  );
}

function DeliveriesPanel({
  alertId,
  channelNames,
}: {
  alertId: string;
  channelNames: Map<string, string>;
}) {
  const intl = useIntl();
  const say = useProblemText();
  const { data, error, isPending } = useQuery({
    queryKey: ["alert-deliveries", alertId],
    queryFn: () => ask(listAlertDeliveries({ path: { id: alertId } })),
    staleTime: 0,
  });

  if (isPending) {
    return (
      <p className="text-sm text-soft">
        <FormattedMessage id="alertsDeliveriesLoading" />
      </p>
    );
  }
  if (error) return <Problem>{say(error)}</Problem>;
  if (!data || data.length === 0) {
    return (
      <p className="text-sm text-soft">
        <FormattedMessage id="alertsDeliveriesNone" />
      </p>
    );
  }
  return (
    <ul className="grid gap-2 rounded-field bg-card p-3 text-sm">
      {data.map((d) => {
        const name = channelNames.get(d.channel_id);
        return (
          <li key={d.channel_id} className="flex flex-wrap items-center gap-x-3 gap-y-1">
            <span className="font-semibold">
              {name ?? <FormattedMessage id="alertsDeliveryUnknownChannel" />}
            </span>
            <span className={d.state === "failed" ? "font-semibold text-problem" : "text-ink"}>
              <FormattedMessage
                id={d.state === "failed" ? "alertsDeliveryFailed" : "alertsDeliverySent"}
              />
            </span>
            {d.error_code && (
              <span className="text-problem">{channelErrorText(intl, d.error_code)}</span>
            )}
            <span className="text-soft">
              <Ago since={d.attempted_at} />
            </span>
          </li>
        );
      })}
    </ul>
  );
}

/** Deleting waits for the server (never optimistic). */
function DeleteAlertDialog({ alert, onClose }: { alert: Alert; onClose: () => void }) {
  const queries = useQueryClient();
  const say = useProblemText();
  const isGone = useRef(false);
  const { mutate, error, isPending } = useMutation({
    mutationFn: () => ask(deleteAlert({ path: { id: alert.id } })),
    onSuccess: () => {
      isGone.current = true;
      onClose();
    },
    onSettled: () => void queries.invalidateQueries({ queryKey: alerts.queryKey }),
  });

  return (
    <Dialog
      title={<FormattedMessage id="alertsDeleteTitle" />}
      text={<FormattedMessage id="alertsDeleteText" />}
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

function Placeholder() {
  const intl = useIntl();
  return (
    <output aria-label={intl.formatMessage({ id: "alertsLoading" })} className="block w-full">
      {[1, 2, 3].map((n) => (
        <span key={n} className="grid gap-2 border-b border-line py-5">
          <span className="h-5 w-40 max-w-full rounded-field bg-card" />
          <span className="h-6 w-64 max-w-full rounded-field bg-card" />
          <span className="h-4 w-96 max-w-full rounded-field bg-card" />
        </span>
      ))}
    </output>
  );
}
