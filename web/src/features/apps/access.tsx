import { queryOptions, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { FormattedMessage } from "react-intl";

import { giveApp, listAppPeople, takeApp } from "../../api";
import { ask, people } from "../../server";
import { useProblemText } from "../../texts/problems";
import { Problem } from "../../ui/form";
import { SwitchRow } from "../../ui/switch";

const allowed = (id: string) =>
  queryOptions({
    queryKey: ["app-people", id],
    queryFn: () => ask(listAppPeople({ path: { id } })),
  });

/** A switch for each member. Admins may open every app. */
export function Access({ id }: { id: string }) {
  const say = useProblemText();
  const queries = useQueryClient();
  const { data: everybody } = useQuery(people);
  const { data: now, error } = useQuery(allowed(id));
  const { queryKey } = allowed(id);

  const change = useMutation({
    mutationFn: async ({ account, may }: { account: string; may: boolean }) => {
      const path = { id, account };
      await ask(may ? giveApp({ path }) : takeApp({ path }));
    },
    // It can be undone, so it shows at once, and goes back if the server refuses.
    onMutate: async ({ account, may }) => {
      await queries.cancelQueries({ queryKey });
      queries.setQueryData(queryKey, (list = []) =>
        may ? [...list, account] : list.filter((one) => one !== account),
      );
    },
    onSettled: () => queries.invalidateQueries({ queryKey }),
  });

  const members = (everybody ?? []).filter(({ role }) => role === "member");
  const problem = change.error ?? error;
  if (members.length === 0 || (!now && !problem)) return null;
  return (
    <section className="grid grid-cols-1 gap-2.5">
      <h2>
        <FormattedMessage id="appWhoTitle" />
      </h2>
      {now && (
        <ul className="rows">
          {members.map((member) => (
            <li key={member.id}>
              <SwitchRow
                isOn={now.includes(member.id)}
                onChange={(may) => change.mutate({ account: member.id, may })}
              >
                {member.name}
              </SwitchRow>
            </li>
          ))}
        </ul>
      )}
      <p className="text-sm text-on-surface-variant">
        <FormattedMessage id="appWhoText" />
      </p>
      {problem && <Problem>{say(problem)}</Problem>}
    </section>
  );
}
