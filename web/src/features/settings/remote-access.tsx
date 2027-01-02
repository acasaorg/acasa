import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type FormEvent, useId, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import {
  connectRemoteAccess,
  type ConnectRemoteAccessRequest,
  disconnectRemoteAccess,
  type RemoteAccessConfigResponse,
} from "../../api";
import { ask, remoteAccessConfig, remoteAccessStatus } from "../../server";
import { useInside } from "../../shell/inside";
import { Page } from "../../shell/page";
import { RemotePill } from "../../shell/remote-pill";
import { useProblemText } from "../../texts/problems";
import type { TextId } from "../../texts/texts";
import { Button, buttonClass } from "../../ui/button";
import { Card } from "../../ui/card";
import { CopyChip, SegmentedControl, StatusPill } from "../../ui/controls";
import { Cancel, Dialog } from "../../ui/dialog";
import { fieldClass, PasswordField } from "../../ui/field";
import { Problem, useForm } from "../../ui/form";
import { Skeleton } from "../../ui/states";
import { focusTitle } from "../../ui/title";
import { storeApps } from "../apps/queries";

type ProviderId = "tailscale" | "headscale" | "netbird" | "pangolin";
type HeadscaleRole = "client" | "control_plane";

const PROVIDER_DESC: Record<string, TextId> = {
  tailscale: "settingsRemoteTailscaleDesc",
  headscale: "settingsRemoteHeadscaleDesc",
  netbird: "settingsRemoteNetbirdDesc",
  pangolin: "settingsRemotePangolinDesc",
};

const stateProblems = new Map<string, TextId>([
  ["remote_not_approved", "errorRemoteNotApproved"],
  ["remote_provider_unavailable", "errorRemoteProviderUnavailable"],
  ["publish_failed", "errorRemotePublishFailed"],
]);

export const RemoteAccess = () => (
  <Page title="settingsRemoteTitle" intro="settingsRemoteIntro">
    <Setup />
  </Page>
);

function Setup() {
  const say = useProblemText();
  const { data: cfg, isPending, error } = useQuery(remoteAccessConfig);

  if (isPending) return <Skeleton className="h-72" />;
  if (error || !cfg) {
    return <Problem>{say(error ?? new Error("internal_error"))}</Problem>;
  }

  return (
    <RemoteAccessPanel
      key={`${cfg.provider}:${cfg.headscale_role}:${cfg.updated_at ?? ""}`}
      cfg={cfg}
    />
  );
}

function RemoteAccessPanel({ cfg }: { cfg: RemoteAccessConfigResponse }) {
  const intl = useIntl();
  const say = useProblemText();
  const queries = useQueryClient();
  const { person } = useInside();

  const initialProvider: ProviderId = cfg.provider === "headscale" ? "headscale" : "tailscale";
  const [selected, setSelected] = useState<ProviderId>(initialProvider);
  const [role, setRole] = useState<HeadscaleRole>(cfg.headscale_role);
  const [isLeaving, setLeaving] = useState(false);
  const [headplaneEnabled, setHeadplaneEnabled] = useState(cfg.headplane_enabled);

  const hostId = useId();
  const authKeyId = useId();
  const controlUrlId = useId();
  const baseDomainId = useId();
  const headplaneId = useId();

  const refresh = async (updated: RemoteAccessConfigResponse) => {
    queries.setQueryData(remoteAccessConfig.queryKey, updated);
    await Promise.all([
      queries.invalidateQueries({ queryKey: remoteAccessStatus.queryKey }),
      queries.invalidateQueries({ queryKey: storeApps.queryKey }),
    ]);
  };

  const connect = useMutation({
    gcTime: 0, // it holds a password
    mutationFn: (body: ConnectRemoteAccessRequest) => ask(connectRemoteAccess({ body })),
    onSuccess: refresh,
  });

  const onSubmit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (connect.isPending) return;
    const fd = new FormData(event.currentTarget);
    const exactly = (key: string) => {
      const val = fd.get(key);
      return typeof val === "string" ? val : "";
    };
    const read = (key: string) => exactly(key).trim();

    connect.mutate({
      provider: selected,
      headscale_role: selected === "headscale" ? role : "client",
      headplane_enabled: selected === "headscale" && role === "control_plane" && headplaneEnabled,
      control_url: selected === "headscale" ? read("control_url") : "",
      base_domain: selected === "headscale" ? read("base_domain") : "",
      hostname: read("hostname"),
      auth_key: read("auth_key"),
      password: exactly("password"),
    });
  };

  const problem = cfg.state === "error" && cfg.error_code;

  return (
    <div className="grid gap-6">
      <Card className="grid grid-cols-1 gap-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex flex-wrap items-center gap-2">
            <RemotePill status={cfg} />
            {cfg.provider === "headscale" && cfg.headscale_role === "control_plane" && (
              <StatusPill>
                <FormattedMessage id="settingsRemoteHeadscaleControlPlane" />
              </StatusPill>
            )}
          </div>

          {cfg.enabled && (
            <Button look="quiet" onClick={() => setLeaving(true)} className="text-problem">
              <FormattedMessage id="settingsRemoteDisconnect" />
            </Button>
          )}
        </div>

        {problem && (
          <Problem>
            <FormattedMessage id={stateProblems.get(problem) ?? "errorRemoteConnectFailed"} />
          </Problem>
        )}

        {cfg.state === "needs_admin" && cfg.action_url && (
          <div className="flex flex-wrap items-center justify-between gap-3 rounded-field bg-surface-container-high p-3.5">
            <p className="text-sm text-on-surface">
              <FormattedMessage id="settingsRemoteSignInHint" />
            </p>
            <a
              href={cfg.action_url}
              target="_blank"
              rel="noreferrer"
              className={buttonClass("main")}
            >
              <FormattedMessage id="settingsRemoteOpenSignIn" />
            </a>
          </div>
        )}

        {cfg.state === "needs_admin" && !cfg.action_url && (
          <p className="rounded-field bg-surface-container-high p-3.5 text-sm text-on-surface">
            <FormattedMessage id="settingsRemoteApproveHint" />
          </p>
        )}

        {cfg.addresses.length > 0 && (
          <div className="grid gap-2 pt-1">
            <p className="text-sm font-semibold text-on-surface-variant">
              <FormattedMessage id="settingsRemoteReachableAt" />
            </p>
            <div className="grid gap-2">
              {cfg.addresses.map((addr) => (
                <CopyChip key={`${addr.label}:${addr.url}`} label={addr.label} value={addr.url} />
              ))}
            </div>
          </div>
        )}

        {cfg.existing_tailscaled && (
          <p className="rounded-field bg-surface-container-high px-3.5 py-2.5 text-sm text-on-surface-variant">
            <FormattedMessage id="settingsRemoteExistingTailscaled" />
          </p>
        )}
      </Card>

      <div className="grid gap-2.5">
        <p className="text-sm font-semibold text-on-surface-variant">
          <FormattedMessage id="settingsRemoteChooseProvider" />
        </p>

        <div className="grid gap-2.5 wide:grid-cols-2">
          {cfg.providers.map((p) => {
            const isAvailable = p.status === "available";
            const isSelected = selected === p.id;
            const descId = PROVIDER_DESC[p.id] ?? "settingsRemoteTailscaleDesc";
            return (
              <button
                key={p.id}
                type="button"
                disabled={!isAvailable}
                aria-pressed={isSelected}
                onClick={() => {
                  if (p.id === "tailscale" || p.id === "headscale") {
                    setSelected(p.id);
                  }
                }}
                className={`grid content-start gap-2 rounded-card p-5 text-left ${
                  isSelected
                    ? "bg-primary-container text-on-primary-container"
                    : "bg-surface-container"
                } ${isAvailable ? "state" : "opacity-65"}`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="font-medium">{p.name}</span>
                  {!isAvailable && (
                    <StatusPill>
                      <FormattedMessage id="settingsRemoteComingSoon" />
                    </StatusPill>
                  )}
                </div>
                <p className={`text-sm ${isSelected ? "" : "text-on-surface-variant"}`}>
                  <FormattedMessage id={descId} />
                </p>
              </button>
            );
          })}
        </div>
      </div>

      <form className="grid gap-4 rounded-card bg-surface-container p-5" onSubmit={onSubmit}>
        {selected === "headscale" && (
          <div className="grid gap-2">
            <p className="text-sm font-semibold text-on-surface">
              <FormattedMessage id="settingsRemoteHeadscaleRoleLabel" />
            </p>
            <SegmentedControl<HeadscaleRole>
              label={intl.formatMessage({ id: "settingsRemoteHeadscaleRoleLabel" })}
              value={role}
              onChange={setRole}
              options={[
                {
                  value: "client",
                  label: <FormattedMessage id="settingsRemoteHeadscaleClient" />,
                },
                {
                  value: "control_plane",
                  label: <FormattedMessage id="settingsRemoteHeadscaleControlPlane" />,
                },
              ]}
            />
          </div>
        )}

        {selected === "headscale" && role === "control_plane" && (
          <p className="rounded-field bg-surface-container-high p-3.5 text-sm text-on-surface">
            <FormattedMessage id="settingsRemoteControlPlaneNotice" />
          </p>
        )}

        {selected === "headscale" && (
          <div className="grid gap-1.5">
            <label htmlFor={controlUrlId} className="text-sm font-semibold">
              <FormattedMessage id="settingsRemoteControlUrlLabel" />
            </label>
            <input
              id={controlUrlId}
              name="control_url"
              type="url"
              required
              defaultValue={cfg.control_url}
              placeholder="https://headscale.example.com"
              className={fieldClass}
            />
          </div>
        )}

        {selected === "headscale" && role === "control_plane" && (
          <>
            <div className="grid gap-1.5">
              <label htmlFor={baseDomainId} className="text-sm font-semibold">
                <FormattedMessage id="settingsRemoteBaseDomainLabel" />
              </label>
              <input
                id={baseDomainId}
                name="base_domain"
                type="text"
                defaultValue={cfg.base_domain || "acasa.internal"}
                placeholder="acasa.internal"
                spellCheck={false}
                autoCapitalize="none"
                className={`${fieldClass} font-mono`}
              />
            </div>

            <div className="flex min-h-11 items-start gap-3">
              <input
                id={headplaneId}
                type="checkbox"
                className="mt-0.5 size-5 shrink-0 accent-primary"
                checked={headplaneEnabled}
                onChange={(event) => setHeadplaneEnabled(event.target.checked)}
              />
              <label htmlFor={headplaneId} className="grid cursor-pointer gap-0.5">
                <span className="text-sm font-semibold text-on-surface">
                  <FormattedMessage id="settingsRemoteHeadplaneLabel" />
                </span>
                <span className="text-sm text-on-surface-variant">
                  <FormattedMessage id="settingsRemoteHeadplaneHelp" />
                </span>
              </label>
            </div>
          </>
        )}

        <div className="grid gap-1.5">
          <label htmlFor={hostId} className="text-sm font-semibold">
            <FormattedMessage id="settingsRemoteHostnameLabel" />
          </label>
          <input
            id={hostId}
            name="hostname"
            type="text"
            defaultValue={cfg.hostname || "acasa"}
            placeholder="acasa"
            spellCheck={false}
            autoCapitalize="none"
            className={`${fieldClass} font-mono`}
          />
        </div>

        {(selected === "tailscale" || role === "client") && (
          <div className="grid gap-1.5">
            <label htmlFor={authKeyId} className="text-sm font-semibold">
              <FormattedMessage id="settingsRemoteAuthKeyLabel" />
            </label>
            <input
              id={authKeyId}
              name="auth_key"
              type="password"
              autoComplete="off"
              placeholder={selected === "tailscale" ? "tskey-auth-…" : "pre-auth key"}
              className={`${fieldClass} font-mono`}
            />
            <p className="text-sm text-on-surface-variant">
              <FormattedMessage id="settingsRemoteAuthKeyHelp" />
            </p>
          </div>
        )}

        <input
          type="text"
          name="username"
          autoComplete="username"
          value={person.name}
          readOnly
          hidden
        />
        <PasswordField name="password" label="passwordLabel" autoComplete="current-password" />

        {connect.error && <Problem>{say(connect.error)}</Problem>}

        <div className="flex flex-wrap items-center gap-3 pt-1">
          <Button busy={connect.isPending}>
            <FormattedMessage id="settingsRemoteConnect" />
          </Button>
        </div>
      </form>

      {isLeaving && <Leave onDone={refresh} onClose={() => setLeaving(false)} />}
    </div>
  );
}

const ABOUT_PROOF = ["wrong_name_or_password"];

/** Asks for the password before remote access is turned off. */
function Leave({
  onDone,
  onClose,
}: {
  onDone: (updated: RemoteAccessConfigResponse) => Promise<void>;
  onClose: () => void;
}) {
  const { person } = useInside();
  const form = useForm({
    send: async ({ password = "" }) =>
      onDone(await ask(disconnectRemoteAccess({ body: { password } }))),
    changes: [],
    onDone: onClose,
  });
  return (
    <Dialog
      title={<FormattedMessage id="settingsRemoteDisconnect" />}
      text={<FormattedMessage id="settingsRemoteDisconnectText" />}
      onClose={onClose}
      focusAfter={focusTitle}
    >
      <form className="grid gap-5" onSubmit={form.submit}>
        <input
          type="text"
          name="username"
          autoComplete="username"
          value={person.name}
          readOnly
          hidden
        />
        <PasswordField
          name="password"
          label="passwordLabel"
          autoComplete="current-password"
          problem={form.about(ABOUT_PROOF)}
        />
        {form.rest(ABOUT_PROOF)}
        <div className="flex flex-wrap justify-end gap-3">
          <Cancel />
          <Button type="submit" look="danger" busy={form.isPending}>
            <FormattedMessage id="settingsRemoteDisconnect" />
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
