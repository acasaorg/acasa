import { queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useId, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { changePassword, endSession, listSessions, type Session } from "../../api";
import { ask } from "../../server";
import { choose, useChoice } from "../../settings";
import { useInside } from "../../shell/inside";
import { Page } from "../../shell/page";
import { useSignOut } from "../../shell/sign-out";
import { useProblemText } from "../../texts/problems";
import type { TextId } from "../../texts/texts";
import { Ago } from "../../ui/ago";
import { Button } from "../../ui/button";
import { PasswordField } from "../../ui/field";
import { ABOUT_PASSWORD, Problem, useForm } from "../../ui/form";
import { deviceOf } from "./device";

const sessions = queryOptions({ queryKey: ["sessions"], queryFn: () => ask(listSessions()) });

export function MyAccount() {
  return (
    <Page title="navAccount">
      <Devices />
      <Password />
      <Look />
    </Page>
  );
}

function Section({ title, children }: { title: TextId; children: ReactNode }) {
  return (
    <section className="grid gap-4">
      <h2>
        <FormattedMessage id={title} />
      </h2>
      {children}
    </section>
  );
}

function Devices() {
  const queries = useQueryClient();
  const say = useProblemText();
  const signOut = useSignOut();
  const { data, error } = useQuery(sessions);
  const end = useMutation({
    mutationFn: (id: string) => ask(endSession({ path: { id } })),
    onSettled: () => queries.invalidateQueries({ queryKey: sessions.queryKey }),
  });
  const problem = end.error ?? error;
  return (
    <Section title="devicesTitle">
      {problem && <Problem>{say(problem)}</Problem>}
      <ul>
        {data?.map((session) => (
          <li
            key={session.id}
            className="flex flex-wrap items-center gap-x-6 gap-y-3 border-b border-line py-4"
          >
            <div className="min-w-0 flex-1 basis-48">
              <p className="font-semibold">
                <Device client={session.client} />
              </p>
              <p className="text-sm text-soft">
                <Used session={session} />
              </p>
            </div>
            <Button
              look="quiet"
              onClick={() => (session.current ? signOut() : end.mutate(session.id))}
            >
              <FormattedMessage id="signOut" />
            </Button>
          </li>
        ))}
      </ul>
    </Section>
  );
}

function Device({ client }: { client: string }) {
  const device = deviceOf(client);
  return device ? (
    <FormattedMessage id="deviceName" values={device} />
  ) : (
    <FormattedMessage id="deviceUnknown" />
  );
}

function Used({ session }: { session: Session }) {
  if (session.current) return <FormattedMessage id="deviceThis" />;
  return (
    <FormattedMessage id="deviceUsed" values={{ ago: <Ago since={session.last_used_at} /> }} />
  );
}

const ABOUT_OLD = ["wrong_name_or_password"];

function Password() {
  const { person } = useInside();
  const [round, setRound] = useState(0); // a new round empties the fields
  const form = useForm({
    send: ({ old = "", next = "" }) =>
      ask(changePassword({ body: { old_password: old, new_password: next } })),
    changes: [sessions.queryKey],
    onDone: () => setRound((n) => n + 1),
  });
  return (
    <Section title="passwordTitle">
      <form key={round} className="grid max-w-md gap-5" onSubmit={form.submit}>
        <input
          type="text"
          name="username"
          autoComplete="username"
          value={person.name}
          readOnly
          hidden
        />
        <PasswordField
          name="old"
          label="passwordCurrentLabel"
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
        {form.isSuccess && (
          <output>
            <FormattedMessage id="passwordChanged" />
          </output>
        )}
        <Button busy={form.isPending}>
          <FormattedMessage id="passwordSave" />
        </Button>
      </form>
    </Section>
  );
}

function Look() {
  const intl = useIntl();
  const say = (id: TextId) => intl.formatMessage({ id });
  return (
    <Section title="lookTitle">
      <div className="grid max-w-md gap-5">
        <Choice
          name="theme"
          label="themeLabel"
          options={[
            ["", say("themeAuto")],
            ["light", say("themeLight")],
            ["dark", say("themeDark")],
          ]}
        />
        <Choice
          name="language"
          label="languageLabel"
          options={[
            ["", say("languageAuto")],
            ["en", "English"], // languages always have their own name
            ["ro", "Română"],
          ]}
        />
      </div>
    </Section>
  );
}

type ChoiceProps = {
  name: "theme" | "language";
  label: TextId;
  options: [value: string, text: string][];
};

function Choice({ name, label, options }: ChoiceProps) {
  const id = useId();
  const value = useChoice(name);
  return (
    <div className="grid gap-1.5">
      <label htmlFor={id} className="font-semibold">
        <FormattedMessage id={label} />
      </label>
      <select
        id={id}
        value={value}
        onChange={(e) => choose(name, e.target.value)}
        className="min-h-12 rounded-field border border-edge bg-card px-3"
      >
        {options.map(([key, text]) => (
          <option key={key} value={key}>
            {text}
          </option>
        ))}
      </select>
    </div>
  );
}
