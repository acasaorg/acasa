import { useMutation, useQueryClient } from "@tanstack/react-query";
import { FormattedMessage } from "react-intl";

import { sawUpdateResult, type UpdateResult } from "../../api";
import { ask, updates } from "../../server";
import { useProblemText } from "../../texts/problems";
import { Button } from "../../ui/button";
import { Problem } from "../../ui/form";

/** Versions are written without the "v" that the programs use, and without the date and
 * the commit that Go adds to a build between two versions. */
export const plain = (version: string) =>
  version.replace(/^v/, "").replace(/-\d{14}-[0-9a-f]{12}(\+dirty)?$/, "-dev");

/** How the last update ended. It stays until an admin says that they have seen it. */
export function Result({ result }: { result: UpdateResult }) {
  const queries = useQueryClient();
  const say = useProblemText();
  const seen = useMutation({
    mutationFn: () => ask(sawUpdateResult({ body: { number: result.number } })),
    onSuccess: (now) => queries.setQueryData(updates.queryKey, now),
  });
  const { worked, from, to, reason } = result;
  return (
    <section className="grid justify-items-start gap-3 rounded-card bg-surface-container p-5">
      <h3 className={worked ? "" : "text-problem"}>
        {worked ? (
          <FormattedMessage id="updateWorked" values={{ version: plain(to) }} />
        ) : (
          <FormattedMessage id="updateFailed" />
        )}
      </h3>
      {!worked && (
        <p>
          <FormattedMessage id="updateFailedText" values={{ version: plain(from) }} />
        </p>
      )}
      {!worked && reason && (
        <p className="max-w-[70ch] text-sm wrap-anywhere text-on-surface-variant">
          <FormattedMessage id="updateReason" values={{ reason }} />
        </p>
      )}
      {seen.error && <Problem>{say(seen.error)}</Problem>}
      <Button look="quiet" busy={seen.isPending} onClick={() => !seen.isPending && seen.mutate()}>
        <FormattedMessage id="done" />
      </Button>
    </section>
  );
}
