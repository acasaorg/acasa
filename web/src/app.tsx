import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { Suspense, use, useEffect } from "react";
import { FormattedMessage, IntlProvider } from "react-intl";

import { FirstPassword, Outside } from "./features/accounts/door";
import { continueToApp } from "./features/apps/continue";
import { type Live, useAway } from "./features/live/live";
import { me } from "./core-server";
import { useChoice } from "./settings";
import { late } from "./shell/late";
import { Updating } from "./shell/updating";
import { Waiting } from "./shell/waiting";
import { chooseLanguage, loadedTexts, loadTexts } from "./texts/texts";
import { BrandMark } from "./ui/brand-mark";

const SignedIn = late(() => import("./shell/signed-in"));

export function App({ live }: { live: Live }) {
  const chosen = useChoice("language");
  const language = chooseLanguage([chosen, ...navigator.languages]);
  const texts = loadedTexts(language) ?? use(loadTexts(language));
  const isAway = useAway(live);
  useEffect(() => {
    document.documentElement.lang = language;
  }, [language]);
  return (
    <IntlProvider locale={language} messages={texts}>
      <QueryClientProvider client={live.queries}>
        {isAway ? <Updating /> : <Door live={live} />}
      </QueryClientProvider>
    </IntlProvider>
  );
}

function Door({ live }: { live: Live }) {
  const { data: person, error } = useQuery({
    ...me,
    refetchInterval: (q) => (q.state.data === undefined && q.state.error ? 3000 : false),
  });
  const inside = person && !person.must_change_password ? person.id : undefined;

  useEffect(() => {
    if (inside) live.start(inside);
  }, [live, inside]);
  useEffect(() => {
    if (inside) void continueToApp();
  }, [inside]);

  if (person === undefined) return error ? <NoServer /> : <Waiting />;
  if (person === null) {
    return (
      <Suspense fallback={<Waiting />}>
        <Outside />
      </Suspense>
    );
  }
  // The keys: what a page remembers belongs to one person and their role too.
  if (!inside) return <FirstPassword key={person.id} name={person.name} />;
  return <SignedIn key={`${person.id} ${person.role}`} person={person} live={live} />;
}

function NoServer() {
  return (
    <main className="grid min-h-dvh place-items-center px-4 py-10">
      <div className="bg-surface-container grid max-w-md justify-items-center gap-4 rounded-panel p-8 text-center">
        <BrandMark className="size-12 opacity-60" />
        <h1>
          <FormattedMessage id="homeOffline" />
        </h1>
        <p className="max-w-[40ch] text-on-surface-variant">
          <FormattedMessage id="homeOfflineText" />
        </p>
      </div>
    </main>
  );
}
