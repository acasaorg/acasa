// Runs once for all tabs. A browser allows about six connections to one address
// over plain HTTP, and every tab would need one that never ends.
import { Connection, type News, type Wish } from "./connection";

const tabs = new Set<MessagePort>();
const connection = new Connection((news: News) => {
  for (const tab of tabs) tab.postMessage(news);
});

addEventListener("connect", (event) => {
  const tab = event instanceof MessageEvent ? event.ports[0] : undefined;
  if (!tab) return;
  tab.addEventListener("message", ({ data }: MessageEvent<Wish>) => {
    if (data.who === null) {
      connection.stop();
      return;
    }
    tabs.add(tab);
    connection.start(data.who, (news) => tab.postMessage(news));
  });
  tab.start();
});
