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

let newest: { language: Language; texts: Record<string, string> } = {
  language: "en",
  // For a page whose texts never arrived.
  texts: {
    brokenTitle: "This page stopped working.",
    brokenText: "Perhaps acasa was updated in the meantime. Loading the page again usually helps.",
    loadAgain: "Load again",
  } satisfies Partial<typeof en>,
};

/** What was on the screen last. For a page that failed, perhaps because of its texts. */
export const newestTexts = () => newest;

const loaded = new Map<Language, Promise<Record<string, string>>>();
const here = new Map<Language, Record<string, string>>();

/** The texts that have arrived. React shows them at once, and waits longer for a promise. */
export const loadedTexts = (language: Language) => here.get(language);

/** Always the same promise for a language, as React's use() needs. */
export function loadTexts(language: Language): Promise<Record<string, string>> {
  let texts = loaded.get(language);
  if (!texts) {
    texts = languages[language]().then((file) => {
      newest = { language, texts: file.default };
      here.set(language, file.default);
      return file.default;
    });
    loaded.set(language, texts);
  }
  return texts;
}
