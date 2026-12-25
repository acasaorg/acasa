import { QueryClient } from "@tanstack/react-query";
import { expect, test } from "vitest";

import type { Account, ActivityEntry } from "../../api";
import { ACTIVITY, me, news } from "../../server";
import { join } from "../activity/timeline";
import type { News } from "./connection";
import { Live } from "./live";

const change = (result: string): ActivityEntry => ({
  id: "change-5",
  at: "2026-12-25T12:00:00.000Z",
  change: { action: "test", result, version: "1.0.0" },
});

const ana: Account = {
  id: "ANA",
  name: "Ana",
  role: "admin",
  must_change_password: false,
  created_at: "2026-12-25T10:00:00.000Z",
};

test("what the server missed can't stay hidden behind old news", () => {
  const queries = new QueryClient();
  const live = new Live(queries);
  const hear = (event: News["event"]) => live.hear({ who: "ANA", event });
  queries.setQueryData(me.queryKey, ana);
  queries.setQueryData([ACTIVITY], "the pages");
  hear({ type: "ready" });
  hear({ type: "activity", activity: change("started") });
  expect(queries.getQueryData(news.queryKey)).toHaveLength(1);

  // acasa-hostd stopped before it could tell the end. Now it is back.
  hear({ type: "activity" });
  expect(queries.getQueryState([ACTIVITY])?.isInvalidated).toBe(true);
  const [entry] = join([[change("done")]], queries.getQueryData(news.queryKey) ?? [], true);
  expect(entry?.change?.result).toBe("done");
});
