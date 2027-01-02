import { createReadStream } from "node:fs";
import { stat } from "node:fs/promises";
import { createServer, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { join } from "node:path";

/** A website with the files of a folder, for what acasad loads. */
export class Site {
  readonly folder: string;
  /** The setup of an app arrives only after this. */
  gate: Promise<unknown> | undefined;
  isDown = false;
  /** Sends only half of an archive, and then nothing until it is false again. */
  isSlow = false;
  private waiting: ServerResponse[] = [];
  private readonly server = createServer((request, answer) => {
    void this.send(request.url ?? "/", request.headers.range, answer);
  });

  constructor(folder: string) {
    this.folder = folder;
  }

  async listen(): Promise<string> {
    await new Promise<void>((done) => {
      this.server.listen(0, "127.0.0.1", done);
    });
    // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- it listens on a port
    return `http://127.0.0.1:${(this.server.address() as AddressInfo).port}`;
  }

  private async send(url: string, range: string | undefined, answer: ServerResponse) {
    if (url.endsWith("/compose.yaml")) await this.gate;
    const file = join(this.folder, url);
    const size = this.isDown
      ? undefined
      : await stat(file).then(
          (s) => s.size,
          () => undefined,
        );
    if (size === undefined) {
      answer.writeHead(404).end();
      return;
    }
    const start = Number(/^bytes=(\d+)-/.exec(range ?? "")?.[1] ?? 0);
    const isHalf = this.isSlow && url.endsWith(".tar.gz");
    answer.writeHead(range ? 206 : 200, {
      "Content-Length": size - start,
      ...(range && { "Content-Range": `bytes ${start}-${size - 1}/${size}` }),
    });
    if (isHalf && start >= size / 2) {
      this.waiting.push(answer);
      return;
    }
    const end = isHalf ? size / 2 - 1 : size - 1;
    createReadStream(file, { start, end }).pipe(answer, { end: !isHalf });
    if (isHalf) this.waiting.push(answer);
  }

  /** The slow connection breaks, and the next one is fast. */
  speedUp() {
    this.isSlow = false;
    for (const answer of this.waiting) answer.destroy();
    this.waiting = [];
  }

  async close() {
    this.speedUp();
    this.server.closeAllConnections();
    await new Promise((done) => {
      this.server.close(done);
    });
  }
}
