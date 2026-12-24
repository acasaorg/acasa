import type { Event as ServerEvent } from "../../api";

/** What the shared connection tells every tab. */
export type News = ServerEvent | { type: "lost" };

/** What a tab tells the shared connection, after signing in and out. */
export type Wish = "start" | "stop";

const RETRY = 3000;

/**
 * One live connection to the server. It connects again by itself until somebody
 * stops it.
 */
export class Connection {
  private source: EventSource | undefined;
  private retry: ReturnType<typeof setTimeout> | undefined;
  private wanted = false;
  private connected = false;
  private metrics: News | undefined;
  private readonly tell: (news: News) => void;

  constructor(tell: (news: News) => void) {
    this.tell = tell;
  }

  /** Connects. A tab that comes later is answered with what is known already. */
  start(tellNewTab: (news: News) => void) {
    this.wanted = true;
    if (this.connected) {
      tellNewTab({ type: "ready" });
      if (this.metrics) tellNewTab(this.metrics);
    } else {
      this.connect();
    }
  }

  /** Ends the connection, and lets every tab find out that nobody is signed in. */
  stop() {
    this.wanted = false;
    this.close();
    this.tell({ type: "lost" });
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
      if (event.type === "metrics") this.metrics = event;
      this.tell(event);
    });
    source.addEventListener("error", () => {
      this.connected = false;
      this.tell({ type: "lost" });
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
  }
}
