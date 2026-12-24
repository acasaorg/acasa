// Copies the texts from acasa-translations and writes down where they came from.
// Usage: bun web/texts.ts <folder of acasa-translations>, or --check
import { $ } from "bun";

const here = `${import.meta.dir}/src/texts`;
const languages = ["en", "ro"];

async function checksum(): Promise<string> {
  const hash = new Bun.CryptoHasher("sha256");
  for (const language of languages)
    hash.update(await Bun.file(`${here}/${language}.json`).arrayBuffer());
  return hash.digest("hex");
}

const from = process.argv[2];
if (!from) throw new Error("usage: bun web/texts.ts <folder of acasa-translations>, or --check");

if (from === "--check") {
  const { sha256 }: { sha256: string } = await Bun.file(`${here}/source.json`).json();
  if (sha256 !== (await checksum())) {
    console.error(
      'The texts in web/src/texts were edited by hand. Change them in acasa-translations and run "make texts".',
    );
    process.exit(1);
  }
} else {
  // Nobody could find out later where such texts came from.
  if ((await $`git status --porcelain catalog`.cwd(from).text()).trim()) {
    console.error("Some texts aren't committed in acasa-translations. Commit them there first.");
    process.exit(1);
  }
  await $`make web`.cwd(from).quiet();
  for (const language of languages)
    await Bun.write(`${here}/${language}.json`, Bun.file(`${from}/dist/web/${language}.json`));
  const commit = (await $`git rev-parse HEAD`.cwd(from).text()).trim();
  await Bun.write(
    `${here}/source.json`,
    `${JSON.stringify({ commit, sha256: await checksum() }, null, 2)}\n`,
  );
}
