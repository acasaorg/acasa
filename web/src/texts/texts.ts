import type en from "./en.json";

declare global {
  // eslint-disable-next-line typescript/no-namespace -- this is how react-intl learns the names
  namespace FormatjsIntl {
    interface Message {
      ids: keyof typeof en;
    }
  }
}

export type TextId = keyof typeof en;

const languages = {
  en: () => import("./en.json"),
  ro: () => import("./ro.json"),
};

export type Language = keyof typeof languages;

const isLanguage = (name: string): name is Language => Object.hasOwn(languages, name);

/** The first language of the browser that acasa speaks. */
export function chooseLanguage(wanted: readonly string[]): Language {
  for (const tag of wanted) {
    const language = tag.toLowerCase().split("-")[0] ?? "";
    if (isLanguage(language)) return language;
  }
  return "en";
}

const loaded = new Map<Language, Promise<Record<string, string>>>();

/** Always the same promise for a language, as React's use() needs. */
export function loadTexts(language: Language): Promise<Record<string, string>> {
  let texts = loaded.get(language);
  if (!texts) {
    texts = languages[language]().then((file) => file.default);
    loaded.set(language, texts);
  }
  return texts;
}
