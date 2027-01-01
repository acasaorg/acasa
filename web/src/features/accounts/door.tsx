// The pages before somebody is inside: setup, signing in and the first password.
import { useQuery, useSuspenseQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { FormattedMessage } from "react-intl";

import brand from "../../../../internal/brand/brand.json";
import { changePassword, claimServer, signIn } from "../../api";
import { ask, httpsStatus, me, setup } from "../../core-server";
import type { TextId } from "../../texts/texts";
import { Button } from "../../ui/button";
import { StatusPill } from "../../ui/status-pill";
import { Field, PasswordField } from "../../ui/field";
import { ABOUT_NAME, ABOUT_PASSWORD, useForm } from "../../ui/form";
import { BrandMark } from "../../ui/brand-mark";
import { Icon } from "../../ui/icons";
import { Title } from "../../ui/title";

function ConnectionPill() {
  const { data } = useQuery(httpsStatus);
  if (!data) return null;
  return (
    <StatusPill>
      <FormattedMessage
        id={data.request_secure ? "widgetAddressesHttpsBadge" : "widgetAddressesHttpBadge"}
      />
    </StatusPill>
  );
}

function PlainHttpNote() {
  const { data } = useQuery(httpsStatus);
  if (!data?.show_plain_http_warning) return null;
  return (
    <aside className="bg-surface-container-high flex items-start gap-3 rounded-tile p-4 text-sm text-on-surface-variant">
      <Icon name="shield" className="size-6 text-primary" />
      <div className="grid gap-1">
        <p className="font-medium text-on-surface">
          <FormattedMessage id="onboardingHttpsPlainTitle" />
        </p>
        <p>
          <FormattedMessage id="onboardingHttpsPlainText" />
        </p>
      </div>
    </aside>
  );
}

function Door({
  title,
  intro,
  step,
  footer,
  children,
}: {
  title: TextId;
  intro?: TextId;
  step?: { current: number; total: number };
  footer?: ReactNode;
  children: ReactNode;
}) {
  return (
    <div className="grid min-h-dvh place-items-center px-4 py-10">
      <div className="grid w-full max-w-md gap-4">
        <main className="bg-surface-container grid gap-6 rounded-panel p-7 wide:p-9">
          <div className="flex items-center justify-between gap-3">
            <div className="flex items-center gap-3">
              <BrandMark className="size-10" />
              <p className="text-[1.375rem] font-semibold tracking-[-0.02em]">{brand.name}</p>
            </div>
            <div className="flex items-center gap-2">
              {step && (
                <StatusPill>
                  <FormattedMessage id="onboardingStep" values={step} />
                </StatusPill>
              )}
              <ConnectionPill />
            </div>
          </div>
          <div className="grid gap-2">
            <Title id={title} />
            {intro && (
              <p className="text-on-surface-variant">
                <FormattedMessage id={intro} />
              </p>
            )}
          </div>
          {children}
        </main>
        {footer}
      </div>
    </div>
  );
}

const ABOUT_CODE = ["wrong_setup_code"];
const ABOUT_OLD = ["wrong_name_or_password"];
const HERE = [me.queryKey, setup.queryKey];

function Setup() {
  const form = useForm({
    send: ({ code = "", name = "", password = "" }) =>
      ask(claimServer({ body: { code, name, password } })),
    changes: HERE,
  });
  return (
    <Door
      title="setupTitle"
      intro="setupIntro"
      step={{ current: 1, total: 3 }}
      footer={<PlainHttpNote />}
    >
      <form className="grid gap-5" onSubmit={form.submit}>
        <Field
          name="code"
          label="setupCodeLabel"
          help="setupCodeHelp"
          autoComplete="off"
          autoCapitalize="characters"
          spellCheck={false}
          className="font-mono tracking-wider uppercase"
          problem={form.about(ABOUT_CODE)}
        />
        <Field
          name="name"
          label="nameLabel"
          help="setupNameHelp"
          autoComplete="username"
          problem={form.about(ABOUT_NAME)}
        />
        <PasswordField
          name="password"
          label="passwordLabel"
          help="passwordHelp"
          autoComplete="new-password"
          problem={form.about(ABOUT_PASSWORD)}
        />
        {form.rest(ABOUT_CODE, ABOUT_NAME, ABOUT_PASSWORD)}
        <Button busy={form.isPending}>
          <FormattedMessage id="setupButton" />
        </Button>
      </form>
    </Door>
  );
}

function SignIn({ isDamaged = false }) {
  const form = useForm({
    send: ({ name = "", password = "" }) => ask(signIn({ body: { name, password } })),
    changes: HERE,
  });
  return (
    <Door title="signInTitle" footer={<PlainHttpNote />}>
      {isDamaged && <Damaged />}
      <form className="grid gap-5" onSubmit={form.submit}>
        <Field name="name" label="nameLabel" autoComplete="username" autoCapitalize="none" />
        <PasswordField name="password" label="passwordLabel" autoComplete="current-password" />
        {form.rest()}
        <Button busy={form.isPending}>
          <FormattedMessage id="signInButton" />
        </Button>
      </form>
    </Door>
  );
}

/** For a member whose password was made by an admin. */
export function FirstPassword({ name }: { name: string }) {
  const form = useForm({
    send: ({ old = "", next = "" }) =>
      ask(changePassword({ body: { old_password: old, new_password: next } })),
    changes: HERE,
  });
  return (
    <Door title="firstPasswordTitle" intro="firstPasswordIntro">
      <form className="grid gap-5" onSubmit={form.submit}>
        {/* So that a password manager saves the new one under the right name. */}
        <input type="text" name="username" autoComplete="username" value={name} readOnly hidden />
        <PasswordField
          name="old"
          label="oldPasswordLabel"
          autoComplete="current-password"
          problem={form.about(ABOUT_OLD)}
        />
        <PasswordField
          name="next"
          label="newPasswordLabel"
          help="passwordHelp"
          autoComplete="new-password"
          problem={form.about(ABOUT_PASSWORD)}
        />
        {form.rest(ABOUT_OLD, ABOUT_PASSWORD)}
        <Button busy={form.isPending}>
          <FormattedMessage id="passwordSave" />
        </Button>
      </form>
    </Door>
  );
}

/** Members can still sign in, so the form stays. */
function Damaged() {
  return (
    <section className="bg-surface-container-high grid gap-3 rounded-tile p-5">
      <h2>
        <FormattedMessage id="damagedTitle" />
      </h2>
      <p className="text-sm text-on-surface-variant">
        <FormattedMessage id="damagedText" />
      </p>
      <code className="rounded-field bg-surface-container-high px-3 py-2 text-sm select-all">
        sudo acasa admin reset
      </code>
    </section>
  );
}

/** What a stranger sees. */
export function Outside() {
  const { data } = useSuspenseQuery(setup);
  switch (data.state) {
    case "waiting":
      return <Setup />;
    case "damaged":
      return <SignIn isDamaged />;
    default:
      return <SignIn />;
  }
}
