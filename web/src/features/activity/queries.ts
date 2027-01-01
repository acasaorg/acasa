import { infiniteQueryOptions } from "@tanstack/react-query";

import { listActivity } from "../../api";
import { ACTIVITY, ask } from "../../server";

export const activity = infiniteQueryOptions({
  queryKey: [ACTIVITY],
  queryFn: ({ pageParam }) =>
    ask(listActivity({ query: { limit: 50, ...(pageParam && { before: pageParam }) } })),
  initialPageParam: "",
  getNextPageParam: ({ older }) => older,
});
