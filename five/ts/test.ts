import { client } from "./api/client.gen";
import { createFolder, getFolder } from "./api";

client.setConfig({ baseUrl: "http://127.0.0.1:8088" });
const say = (name: string, value: unknown) => console.log(`${name}: ${JSON.stringify(value)}`);

const full = await getFolder({ path: { id: "full" } });
say("big number", full.data?.items[0]?.size);
say("left out", full.data?.items[1]?.note === undefined);
say("time", full.data?.shared);
const empty = await getFolder({ path: { id: "empty" } });
say("null list", empty.data?.tags);
const none = await getFolder({ path: { id: "nope" } });
say("404", [none.response?.status, none.error?.code, none.error?.values]);
const taken = await createFolder({ body: { id: "full" } });
say("409", [taken.response?.status, taken.error?.code]);
const made = await createFolder({ body: { id: "new", shared: new Date(0).toISOString() } });
say("201", [made.response?.status, made.data?.shared]);
for (const id of ["newer-field", "newer-kind", "whole", "nano"]) {
  const answer = await getFolder({ path: { id } });
  say(id, [answer.data?.items[0]?.kind, answer.data?.items[0]?.modified]);
}
