// The pages before somebody is inside: setup, signing in and the first password.
import { useSuspenseQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { FormattedMessage } from "react-intl";

import brand from "../../../../internal/brand/brand.json";
import { changePassword, claimServer, signIn } from "../../api";
import { ask, me, setup } from "../../server";
import type { TextId } from "../../texts/texts";
import { Button } from "../../ui/button";
import { Field, PasswordField } from "../../ui/field";
import { ABOUT_NAME, ABOUT_PASSWORD, useForm } from "../../ui/form";
import { House } from "../../ui/house";

function Door({ title, intro, children }: { title: TextId; intro?: TextId; children: ReactNode }) {
  return (
    <div className="grid min-h-dvh grid-rows-[auto_1fr] wide:grid-cols-2 wide:grid-rows-1">
      <div className="flex flex-col justify-between overflow-hidden bg-wall text-on-wall">
        <p className="px-6 py-4 text-xl font-bold wide:px-10">{brand.name}</p>
        <div className="mx-auto w-full max-w-60 px-6 wide:max-w-xl">
          <House look="fine" />
        </div>
      </div>
      <main className="mx-auto grid w-full max-w-md content-center gap-6 px-6 py-10">
        <div className="grid gap-3">
          <h1>
            <FormattedMessage id={title} />
          </h1>
          {intro && (
            <p className="text-soft">
              <FormattedMessage id={intro} />
            </p>
          )}
        </div>
        {children}
      </main>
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
    <Door title="setupTitle" intro="setupIntro">
      <form className="grid gap-5" onSubmit={form.submit}>
        <Field
          name="code"
          label="setupCodeLabel"
          help="setupCodeHelp"
          autoComplete="off"
          autoCapitalize="characters"
          spellCheck={false}
          className="uppercase"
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
    <Door title="signInTitle">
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
    <section className="grid gap-3 rounded-panel bg-card p-5">
      <h2>
        <FormattedMessage id="damagedTitle" />
      </h2>
      <p>
        <FormattedMessage id="damagedText" />
      </p>
      <code className="select-all">sudo acasa admin reset</code>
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
