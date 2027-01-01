import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { type Account, createMember, deleteMember, renameAccount, resetMember } from "../../api";
import { ask, me, people } from "../../server";
import { useInside } from "../../shell/inside";
import { NotHere } from "../../shell/not-here";
import { Page } from "../../shell/page";
import { Avatar } from "../../shell/top-bar";
import { useProblemText } from "../../texts/problems";
import { Button } from "../../ui/button";
import { Cancel, Dialog } from "../../ui/dialog";
import { Field } from "../../ui/field";
import { ABOUT_NAME, Problem, useForm } from "../../ui/form";
import { tell } from "../../ui/message";
import { Row, Rows, RowsPlaceholder } from "../../ui/list";
import { focusTitle } from "../../ui/title";
import { makeFirstPassword } from "./first-password";

type Open =
  | { what: "add" }
  | { what: "rename" | "reset" | "remove"; person: Account }
  | { what: "give"; name: string; password: string };

export function People() {
  const { person } = useInside();
  return person.role === "admin" ? <List /> : <NotHere />;
}

function List() {
  const { data, error } = useQuery(people);
  const [open, setOpen] = useState<Open>();
  const say = useProblemText();
  const intl = useIntl();
  const { person: self } = useInside();
  return (
    <Page
      title="navPeople"
      intro="peopleIntro"
      action={
        <Button type="button" onClick={() => setOpen({ what: "add" })}>
          <FormattedMessage id="addPerson" />
        </Button>
      }
    >
      {error && <Problem>{say(error)}</Problem>}
      {!data && !error && <RowsPlaceholder label={intl.formatMessage({ id: "navPeople" })} />}
      {data && (
        <Rows>
          {data.map((person) => (
            <Row
              key={person.id}
              lead={<Avatar name={person.name} className="size-10" />}
              titleId={person.id}
              title={person.name}
              text={<Role person={person} isSelf={person.id === self.id} />}
              end={
                <>
                  <Button
                    look="quiet"
                    aria-describedby={person.id}
                    onClick={() => setOpen({ what: "rename", person })}
                  >
                    <FormattedMessage id="rename" />
                  </Button>
                  {person.role !== "admin" && (
                    <>
                      <Button
                        look="quiet"
                        aria-describedby={person.id}
                        onClick={() => setOpen({ what: "reset", person })}
                      >
                        <FormattedMessage id="resetPerson" />
                      </Button>
                      <Button
                        look="quiet"
                        aria-describedby={person.id}
                        onClick={() => setOpen({ what: "remove", person })}
                      >
                        <FormattedMessage id="remove" />
                      </Button>
                    </>
                  )}
                </>
              }
            />
          ))}
        </Rows>
      )}
      {open && <Window open={open} setOpen={setOpen} />}
    </Page>
  );
}

function Role({ person, isSelf }: { person: Account; isSelf: boolean }) {
  return (
    <>
      <FormattedMessage id={person.role === "admin" ? "roleAdmin" : "roleMember"} />
      {isSelf && (
        <>
          {" · "}
          <FormattedMessage id="peopleYou" />
        </>
      )}
      {person.must_change_password && (
        <>
          {" · "}
          <FormattedMessage id="peopleWaiting" />
        </>
      )}
    </>
  );
}

function Window({ open, setOpen }: { open: Open; setOpen: (open: Open | undefined) => void }) {
  const close = () => setOpen(undefined);
  const give = (name: string, password: string) => setOpen({ what: "give", name, password });
  switch (open.what) {
    case "add":
      return <Add onClose={close} onDone={give} />;
    case "rename":
      return <Rename person={open.person} onClose={close} />;
    case "reset":
      return <Reset person={open.person} onClose={close} onDone={give} />;
    case "remove":
      return <Remove person={open.person} onClose={close} />;
    case "give":
      return (
        <Dialog
          title={<FormattedMessage id="passwordGive" values={{ name: open.name }} />}
          text={<FormattedMessage id="passwordGiveText" />}
          onClose={close}
          isOnlyNow
        >
          <code className="rounded-field bg-surface-container-high p-4 text-center text-xl select-all">
            {open.password}
          </code>
          <Button type="button" onClick={close}>
            <FormattedMessage id="done" />
          </Button>
        </Dialog>
      );
  }
}

type Given = { onClose: () => void; onDone: (name: string, password: string) => void };

const Buttons = ({ children }: { children: ReactNode }) => (
  <div className="flex flex-wrap justify-end gap-3">
    <Cancel />
    {children}
  </div>
);

function Add({ onClose, onDone }: Given) {
  const [password] = useState(makeFirstPassword);
  const form = useForm({
    send: ({ name = "" }) => ask(createMember({ body: { name, password } })),
    changes: [people.queryKey],
    onDone: ({ name = "" }) => onDone(name, password),
  });
  return (
    <Dialog
      title={<FormattedMessage id="addPerson" />}
      text={<FormattedMessage id="addPersonText" />}
      onClose={onClose}
    >
      <form className="grid gap-5" onSubmit={form.submit}>
        <Field name="name" label="nameLabel" autoComplete="off" problem={form.about(ABOUT_NAME)} />
        {form.rest(ABOUT_NAME)}
        <Buttons>
          <Button busy={form.isPending}>
            <FormattedMessage id="add" />
          </Button>
        </Buttons>
      </form>
    </Dialog>
  );
}

function Rename({ person, onClose }: { person: Account; onClose: () => void }) {
  const form = useForm({
    send: ({ name = "" }) => ask(renameAccount({ path: { id: person.id }, body: { name } })),
    changes: [people.queryKey, me.queryKey],
    onDone: onClose,
  });
  return (
    <Dialog
      title={<FormattedMessage id="rename" />}
      text={<FormattedMessage id="renameText" values={{ name: person.name }} />}
      onClose={onClose}
    >
      <form className="grid gap-5" onSubmit={form.submit}>
        <Field
          name="name"
          label="nameLabel"
          autoComplete="off"
          defaultValue={person.name}
          problem={form.about(ABOUT_NAME)}
        />
        {form.rest(ABOUT_NAME)}
        <Buttons>
          <Button busy={form.isPending}>
            <FormattedMessage id="save" />
          </Button>
        </Buttons>
      </form>
    </Dialog>
  );
}

/** One request after a question. */
function useStep(send: () => Promise<unknown>, onDone: () => void) {
  const queries = useQueryClient();
  const say = useProblemText();
  const { mutate, error, isPending } = useMutation({
    mutationFn: send,
    gcTime: 0, // it can hold a password
    onSuccess: onDone,
    onSettled: () => queries.invalidateQueries({ queryKey: people.queryKey }),
  });
  return {
    isPending,
    go: () => !isPending && mutate(),
    problem: error && <Problem>{say(error)}</Problem>,
  };
}

function Reset({ person, onClose, onDone }: Given & { person: Account }) {
  const [password] = useState(makeFirstPassword);
  const step = useStep(
    () => ask(resetMember({ path: { id: person.id }, body: { password } })),
    () => onDone(person.name, password),
  );
  return (
    <Dialog
      title={<FormattedMessage id="resetPersonTitle" values={{ name: person.name }} />}
      text={<FormattedMessage id="resetPersonText" />}
      onClose={onClose}
    >
      {step.problem}
      <Buttons>
        <Button type="button" busy={step.isPending} onClick={step.go}>
          <FormattedMessage id="resetPersonButton" />
        </Button>
      </Buttons>
    </Dialog>
  );
}

function Remove({ person, onClose }: { person: Account; onClose: () => void }) {
  const isGone = useRef(false); // and with it the button that opened this
  const step = useStep(
    () => ask(deleteMember({ path: { id: person.id } })),
    () => {
      isGone.current = true;
      onClose();
      tell("somethingDeleted", { name: person.name });
    },
  );
  return (
    <Dialog
      title={<FormattedMessage id="removeTitle" values={{ name: person.name }} />}
      text={<FormattedMessage id="removeText" />}
      onClose={onClose}
      focusAfter={() => (isGone.current ? focusTitle() : null)}
    >
      {step.problem}
      <Buttons>
        <Button look="danger" busy={step.isPending} onClick={step.go}>
          <FormattedMessage id="remove" />
        </Button>
      </Buttons>
    </Dialog>
  );
}
