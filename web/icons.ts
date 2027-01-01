// Writes the icons that acasa uses from Material Symbols (rounded, filled) as paths.
// Usage: bun icons.ts <file>
import names from "../design/icons.json" with { type: "json" };

const FROM = "node_modules/@material-symbols/svg-400/rounded";

async function pathOf(symbol: string): Promise<string> {
  const svg = await Bun.file(`${import.meta.dir}/${FROM}/${symbol}-fill.svg`).text();
  const path = /^<svg [^>]*viewBox="0 -960 960 960"><path d="([^"]+)"\/><\/svg>$/.exec(svg)?.[1];
  if (!path) throw new Error(`${symbol} is not one path`);
  return path;
}

export async function iconsAsCode(): Promise<string> {
  const lines = await Promise.all(
    Object.entries(names).map(async ([name, symbol]) => `  ${name}: "${await pathOf(symbol)}",`),
  );
  return [
    '// Written by "make generate" from design/icons.json.',
    "// Material Symbols by Google, Apache License 2.0. See THIRD_PARTY_NOTICES.md.",
    "export const symbols = {",
    ...lines,
    "};\n",
  ].join("\n");
}

if (import.meta.main) {
  const file = process.argv[2];
  if (!file) throw new Error("usage: bun icons.ts <file>");
  await Bun.write(file, await iconsAsCode());
}
