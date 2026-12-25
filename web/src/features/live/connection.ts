import type { Event as ServerEvent } from "../../api";

/** What the shared connection tells every tab. */
export type News = {
  /** Whose news it is. The tabs of a browser share one cookie, so one connection, and
   * after somebody else signs in, a tab may still show the person before. */
  who: string;
  event: ServerEvent | { type: "lost" };
};

/** What a tab tells the shared connection: connect for this account, or for nobody. */
export type Wish = { who: string | null };

const RETRY = 3000;

/**
 * One live connection to the server. It connects again by itself until somebody
 * stops it.
 */
export class Connection {
  private source: EventSource | undefined;
  private retry: ReturnType<typeof setTimeout> | undefined;
  private who = "";
  private wanted = false;
  private connected = false;
  private metrics: News | undefined;
  /** acasa is being replaced. A tab that comes in between has to know. */
  private updating: News | undefined;
  private readonly tell: (news: News) => void;

  constructor(tell: (news: News) => void) {
    this.tell = tell;
  }

  /** Connects. A tab that comes later is answered with what is known already. */
  start(who: string, tellNewTab: (news: News) => void) {
    this.wanted = true;
    if (who !== this.who) {
      this.close(); // it was opened with the cookie of somebody else
      this.who = who;
    }
    if (this.connected) {
      tellNewTab({ who, event: { type: "ready" } });
      if (this.metrics) tellNewTab(this.metrics);
      if (this.updating) tellNewTab(this.updating);
    } else {
      this.connect();
    }
  }

  /** Ends the connection, and lets every tab find out that nobody is signed in. */
  stop() {
    this.wanted = false;
    this.close();
    this.tell({ who: this.who, event: { type: "lost" } });
    this.who = "";
  }

  /** The server refused. Asking again is pointless if nobody is signed in. */
  private async refused() {
    const status = await fetch("/api/v1/session").then(
      (answer) => answer.status,
      () => 0,
    );
    if (!this.wanted) return;
    if (status === 401) {
      this.stop();
      return;
    }
    clearTimeout(this.retry);
    this.retry = setTimeout(() => this.connect(), RETRY);
  }

  private connect() {
    if (!this.wanted || (this.source && this.source.readyState !== EventSource.CLOSED)) return;
    this.close();
    const source = new EventSource("/api/v1/events");
    this.source = source;
    source.addEventListener("message", ({ data }: MessageEvent<string>) => {
      const event: ServerEvent = JSON.parse(data);
      this.connected = true;
      // The browser may have connected again with a newer cookie. The server knows.
      if (event.type === "ready" && event.account_id !== undefined) {
        if (event.account_id !== this.who) this.metrics = undefined;
        this.who = event.account_id;
      }
      const news = { who: this.who, event };
      if (event.type === "metrics") this.metrics = news;
      if (event.type === "updating") this.updating = event.updating_to ? news : undefined;
      if (event.type === "ready") this.updating = undefined;
      this.tell(news);
    });
    source.addEventListener("error", () => {
      this.connected = false;
      this.tell({ who: this.who, event: { type: "lost" } });
      // The browser tries again after a broken connection, but not after a refusal.
      if (source.readyState === EventSource.CLOSED) void this.refused();
    });
  }

  private close() {
    clearTimeout(this.retry);
    this.source?.close();
    this.source = undefined;
    this.connected = false;
    this.metrics = undefined;
    this.updating = undefined;
  }
}
