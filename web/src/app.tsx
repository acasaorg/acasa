import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { type ReactNode, Suspense, useEffect } from "react";
import { FormattedMessage, IntlProvider } from "react-intl";

import type { Live } from "./features/live/live";
import { FirstPassword, Outside } from "./features/accounts/door";
import { Home } from "./features/home/home";
import { me } from "./server";
import type { Language } from "./texts/texts";
import { House } from "./ui/house";

type Props = { language: Language; texts: Record<string, string>; live: Live };

export function App({ language, texts, live, children }: Props & { children?: ReactNode }) {
  return (
    <IntlProvider locale={language} messages={texts}>
      <QueryClientProvider client={live.queries}>
        {children ?? <Page live={live} />}
      </QueryClientProvider>
    </IntlProvider>
  );
}

function Page({ live }: { live: Live }) {
  const { data: person, error } = useQuery({
    ...me,
    refetchInterval: (q) => (q.state.data === undefined && q.state.error ? 3000 : false),
  });
  const inside = person && !person.must_change_password ? person.id : undefined;

  useEffect(() => {
    if (inside) live.start(inside);
  }, [live, inside]);

  if (person === undefined) return error ? <NoServer /> : <Waiting />;
  if (person === null) {
    return (
      <Suspense fallback={<Waiting />}>
        <Outside />
      </Suspense>
    );
  }
  // The key: what a page remembers belongs to one person too.
  return inside ? (
    <Home key={inside} live={live} />
  ) : (
    <FirstPassword key={person.id} name={person.name} />
  );
}

/** The wall alone. The answer is usually here before anybody notices. */
const Waiting = () => <div className="min-h-dvh bg-wall" aria-busy />;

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
