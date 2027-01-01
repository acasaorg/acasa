import { queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { changePassword, endSession, listSessions, type Session } from "../../api";
import { ask } from "../../server";
import { useInside } from "../../shell/inside";
import { Page } from "../../shell/page";
import { useSignOut } from "../../shell/sign-out";
import { useProblemText } from "../../texts/problems";
import type { TextId } from "../../texts/texts";
import { Ago } from "../../ui/ago";
import { Button } from "../../ui/button";
import { PasswordField } from "../../ui/field";
import { ABOUT_PASSWORD, Problem, useForm } from "../../ui/form";
import { Card } from "../../ui/card";
import { Row, Rows, RowsPlaceholder } from "../../ui/list";
import { deviceOf } from "./device";

const sessions = queryOptions({ queryKey: ["sessions"], queryFn: () => ask(listSessions()) });

export function MyAccount() {
  return (
    <Page title="settingsAccount">
      <Devices />
      <Password />
    </Page>
  );
}

const Part = ({ title, children }: { title: TextId; children: ReactNode }) => (
  <section className="grid grid-cols-1 gap-2.5">
    <h3>
      <FormattedMessage id={title} />
    </h3>
    {children}
  </section>
);

function Devices() {
  const intl = useIntl();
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
    <Part title="devicesTitle">
      {problem && <Problem>{say(problem)}</Problem>}
      {!data && !error && (
        <RowsPlaceholder label={intl.formatMessage({ id: "devicesTitle" })} count={1} />
      )}
      {data && (
        <Rows>
          {data.map((session) => (
            <Row
              key={session.id}
              title={<Device client={session.client} />}
              text={<Used session={session} />}
              end={
                <Button
                  look="quiet"
                  onClick={() => (session.current ? signOut() : end.mutate(session.id))}
                >
                  <FormattedMessage id="signOut" />
                </Button>
              }
            />
          ))}
        </Rows>
      )}
    </Part>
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
    <Part title="passwordTitle">
      <Card>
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
      </Card>
    </Part>
  );
}
