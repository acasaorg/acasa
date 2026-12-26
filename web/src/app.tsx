import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { Suspense, use, useEffect } from "react";
import { FormattedMessage, IntlProvider } from "react-intl";

import { FirstPassword, Outside } from "./features/accounts/door";
import { continueToApp } from "./features/apps/continue";
import { type Live, useAway } from "./features/live/live";
import { me } from "./server";
import { useChoice } from "./settings";
import { late } from "./shell/late";
import { Updating } from "./shell/updating";
import { Waiting } from "./shell/waiting";
import { chooseLanguage, loadedTexts, loadTexts } from "./texts/texts";
import { House } from "./ui/house";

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
    <main className="grid min-h-dvh content-center justify-items-center gap-4 bg-wall px-6 text-center text-on-wall">
      <div className="w-full max-w-sm">
        <House look="dark" />
      </div>
      <h1>
        <FormattedMessage id="homeOffline" />
      </h1>
      <p className="max-w-[44ch]">
        <FormattedMessage id="homeOfflineText" />
      </p>
    </main>
  );
}
