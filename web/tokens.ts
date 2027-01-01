// Writes the colours, corners and movements of design/tokens.json as CSS
// variables. Usage: bun tokens.ts <file>
import tokens from "../design/tokens.json" with { type: "json" };

export function tokensAsCss(): string {
  const colors = Object.entries(tokens.color).map(
    ([name, c]) => `  --color-${name}: light-dark(${c.light}, ${c.dark});`,
  );
  const corners = Object.entries(tokens.radius).map(
    ([name, value]) => `  --radius-${name}: ${value};`,
  );
  const motion = Object.entries(tokens.motion).map(
    ([name, m]) => `  --motion-${name}: ${m.value};`,
  );
  return `/* Written by "make generate" from design/tokens.json. */\n@theme {\n  --color-*: initial;\n${[...colors, ...corners].join("\n")}\n}\n\n:root {\n${motion.join("\n")}\n}\n`;
}

if (import.meta.main) {
  const file = process.argv[2];
  if (!file) throw new Error("usage: bun tokens.ts <file>");
  await Bun.write(file, tokensAsCss());
}
