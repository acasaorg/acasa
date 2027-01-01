import { type QueryKey, useMutation, useQueryClient } from "@tanstack/react-query";
import type { ReactNode, SubmitEvent } from "react";

import { Refused } from "../core-server";
import { useProblemText } from "../texts/problems";

type Options = {
  /** Sends the fields, by their names. */
  send: (values: Record<string, string>) => Promise<unknown>;
  /** What can be different afterwards, also when it didn't work. */
  changes: QueryKey[];
  onDone?: (values: Record<string, string>) => void;
};

/** Sends a form. Problems appear below the field that they are about. */
export function useForm({ send, changes, onDone }: Options) {
  const queries = useQueryClient();
  const say = useProblemText();
  const { mutate, error, isPending, isSuccess } = useMutation({
    mutationFn: send,
    gcTime: 0, // it can hold a password
    onSuccess: (_, values) => onDone?.(values),
    onSettled: () =>
      Promise.all(changes.map((queryKey) => queries.invalidateQueries({ queryKey }))),
  });
  const code = error instanceof Refused ? error.code : "";
  return {
    isPending,
    isSuccess,
    submit: (event: SubmitEvent<HTMLFormElement>) => {
      event.preventDefault();
      if (isPending) return;
      const values: Record<string, string> = {};
      for (const [name, value] of new FormData(event.currentTarget)) {
        if (typeof value === "string") values[name] = value;
      }
      mutate(values);
    },
    /** What is wrong with a field, if one of these codes is the reason. */
    about: (codes: string[]) => (error && codes.includes(code) ? say(error) : undefined),
    /** What is wrong, if it is about none of the fields. */
    rest: (...fields: string[][]) =>
      error && !fields.flat().includes(code) && <Problem>{say(error)}</Problem>,
  };
}

export function Problem({ children }: { children: ReactNode }) {
  return (
    <p role="alert" className="text-problem">
      {children}
    </p>
  );
}

export const ABOUT_NAME = ["bad_name", "name_taken"];
export const ABOUT_PASSWORD = [
  "password_too_short",
  "password_too_long",
  "password_common",
  "password_same",
];
