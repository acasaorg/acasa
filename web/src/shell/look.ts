import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { type AccountPreferences, saveMyPreferences } from "../api";
import { ask, myPreferences, serverSettings } from "../server";
import { choose, resolveTheme } from "../settings";

const NOTHING: AccountPreferences = {
  theme: "system",
  backdrop: "",
  home_layout: [],
  onboarding_completed: false,
};

type Change = Partial<Omit<AccountPreferences, "updated_at">>;

/** What a person chose about the look. A change shows at once, and goes back if the
 * server refuses it. */
export function usePreferences() {
  const queries = useQueryClient();
  const { data } = useQuery(myPreferences);
  const { data: server } = useQuery(serverSettings);

  const show = (next: AccountPreferences) => {
    queries.setQueryData(myPreferences.queryKey, next);
    choose("theme", resolveTheme(next.theme, server?.default_theme));
  };
  const { mutate, error } = useMutation({
    mutationFn: async (part: Change) => {
      // Everything is saved together, so what the server has must be known first.
      const now = queries.getQueryData<AccountPreferences>(myPreferences.queryKey);
      const known = now ?? (await queries.fetchQuery(myPreferences));
      const { updated_at: _, ...body } = { ...known, ...part };
      show(body);
      return ask(saveMyPreferences({ body }));
    },
    onMutate: (part) => {
      const before = queries.getQueryData<AccountPreferences>(myPreferences.queryKey);
      if (!before) return undefined;
      // An older answer that is still on its way must not undo this.
      void queries.cancelQueries({ queryKey: myPreferences.queryKey }, { revert: false });
      show({ ...before, ...part });
      return before;
    },
    onError: (_, _part, before) => before && show(before),
  });
  return {
    preferences: data ?? NOTHING,
    isKnown: data !== undefined,
    error,
    change: (part: Change) => mutate(part),
  };
}
