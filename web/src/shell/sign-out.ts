import { useMutation, useMutationState, useQueryClient } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";

import { signOut } from "../api";
import { ask, me, Refused } from "../server";
import { useInside } from "./inside";

const KEY = ["sign-out"];

/** Why the last try to sign out didn't work. The header shows it on every page:
 * somebody could walk away from a shared computer and still be signed in. */
export const useSignOutError = () =>
  useMutationState({ filters: { mutationKey: KEY }, select: (m) => m.state.error }).at(-1);

export function useSignOut() {
  const queries = useQueryClient();
  const { live } = useInside();
  const router = useRouter();
  const { mutate } = useMutation({
    mutationKey: KEY,
    mutationFn: () =>
      ask(signOut()).catch((error: unknown) => {
        // The session ended somewhere else already.
        if (!(error instanceof Refused && error.code === "signed_out")) throw error;
      }),
    onSuccess: () => {
      live.stop();
      void router.navigate({ to: "/", replace: true }); // the next person begins at home
      queries.setQueryData(me.queryKey, null);
    },
  });
  return () => mutate();
}
