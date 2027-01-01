import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { type KeyboardEvent, useId, useRef, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { useInside } from "../../shell/inside";
import { usePreferences } from "../../shell/look";
import { pagesFor } from "../../shell/pages";
import { useSignOut } from "../../shell/sign-out";
import type { TextId } from "../../texts/texts";
import { Icon, type IconName } from "../../ui/icons";
import { Modal } from "../../ui/modal";
import { focusTitle } from "../../ui/title";
import { AppIcon } from "../apps/icon";
import { storeApps } from "../apps/queries";
import { sectionsFor } from "../settings/sections";

type Hit = {
  id: string;
  name: string;
  icon: IconName | { name: string; svg: string | undefined };
  go: () => void;
};

const show = (hit: HTMLElement | null) => hit?.scrollIntoView({ block: "nearest" });

/** Finds pages, apps, settings and a few actions. */
export default function Find({ onClose }: { onClose: () => void }) {
  const intl = useIntl();
  const navigate = useNavigate();
  const signOut = useSignOut();
  const { person } = useInside();
  const { change } = usePreferences();
  const { data: apps } = useQuery(storeApps);
  const [search, setSearch] = useState("");
  const [at, setAt] = useState(0);
  const hasChosen = useRef(false);
  const id = useId();
  const say = (text: TextId) => intl.formatMessage({ id: text });

  const pages = pagesFor(person).map(({ to, text, icon }): Hit => ({
    id: to,
    name: say(text),
    icon,
    go: () => void navigate({ to }),
  }));
  const sections = sectionsFor(person).map(({ id: section, title, icon }): Hit => ({
    id: section,
    name: say(title),
    icon,
    go: () => void navigate({ to: "/settings/$section", params: { section } }),
  }));
  const known = new Set(pages.map(({ name }) => name));
  const all: { title: TextId; hits: Hit[] }[] = [
    {
      title: "navLabel",
      hits: [
        ...pages,
        {
          id: "/alerts",
          name: say("navAlerts"),
          icon: "alerts",
          go: () => void navigate({ to: "/alerts" }),
        },
      ],
    },
    {
      title: "navApps",
      hits: (apps ?? [])
        .filter((app) => app.installed || search)
        .map((app) => ({
          id: `app-${app.id}`,
          name: app.name,
          icon: { name: app.name, svg: app.icon_svg },
          go: () => void navigate({ to: "/apps/$id", params: { id: app.id } }),
        })),
    },
    { title: "navSettings", hits: sections.filter(({ name }) => !known.has(name)) },
    {
      title: "themeLabel",
      hits: (
        [
          ["system", "themeAuto"],
          ["light", "themeLight"],
          ["dark", "themeDark"],
        ] as const
      ).map(([theme, text]) => ({
        id: theme,
        name: say(text),
        icon: "theme",
        go: () => change({ theme }),
      })),
    },
    {
      title: "findActions",
      hits: [{ id: "sign-out", name: say("signOut"), icon: "logout", go: signOut }],
    },
  ];
  const wanted = search.trim().toLocaleLowerCase(intl.locale);
  const found = all
    .map(({ title, hits }) => ({
      title,
      hits: hits.filter(({ name }) => name.toLocaleLowerCase(intl.locale).includes(wanted)),
    }))
    .filter(({ hits }) => hits.length > 0);
  const hits = found.flatMap((group) => group.hits);
  const current = hits[at];

  const choose = (hit: Hit) => {
    hasChosen.current = true;
    onClose();
    hit.go();
  };
  const onKeyDown = (event: KeyboardEvent) => {
    if (event.nativeEvent.isComposing || hits.length === 0) return;
    if (event.key === "Enter" && current) choose(current);
    else if (event.key === "ArrowDown") setAt((at + 1) % hits.length);
    else if (event.key === "ArrowUp") setAt((at + hits.length - 1) % hits.length);
    else return;
    event.preventDefault();
  };

  return (
    <Modal
      label={say("find")}
      onClose={onClose}
      focusAfter={() => (hasChosen.current ? focusTitle() : null)}
      className="mt-3 max-h-[min(40rem,calc(100dvh-1.5rem))] w-[min(42.5rem,calc(100vw-1.5rem))] overflow-hidden"
    >
      <div className="flex max-h-[inherit] flex-col p-2.5">
        <label className="flex h-13 shrink-0 items-center gap-3 rounded-full bg-surface-container-high px-4.5 text-on-surface-variant has-focus-visible:outline-2 has-focus-visible:outline-primary">
          <Icon name="search" />
          <input
            // The one thing to do here is to type.
            // oxlint-disable-next-line jsx-a11y/no-autofocus
            autoFocus
            type="text"
            role="combobox"
            autoComplete="off"
            aria-expanded="true"
            aria-controls={`${id}-list`}
            aria-activedescendant={current && `${id}-${current.id}`}
            aria-label={say("findPlaceholder")}
            placeholder={say("findPlaceholder")}
            value={search}
            onChange={(event) => {
              setSearch(event.target.value);
              setAt(0);
            }}
            onKeyDown={onKeyDown}
            className="h-full w-full bg-transparent text-base text-on-surface outline-0 placeholder:text-on-surface-variant"
          />
        </label>
        {hits.length === 0 && (
          <output className="px-4.5 py-5 text-on-surface-variant">
            <FormattedMessage id="findNothing" />
          </output>
        )}
        {/* A list that belongs to a field, as the pattern of a combobox describes it. */}
        <div
          id={`${id}-list`}
          // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role
          role="listbox"
          aria-label={say("find")}
          className="min-h-0 overflow-y-auto"
        >
          {found.map(({ title, hits: inGroup }) => (
            // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role
            <div key={title} role="group" aria-labelledby={`${id}-${title}`}>
              <p
                id={`${id}-${title}`}
                className="px-3 pt-4 pb-1.5 text-sm font-medium text-on-surface-variant"
              >
                <FormattedMessage id={title} />
              </p>
              {inGroup.map((hit) => (
                // The keyboard is in the field above, which says what is chosen.
                // oxlint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/interactive-supports-focus
                <div
                  key={hit.id}
                  ref={hit === current ? show : null}
                  id={`${id}-${hit.id}`}
                  // oxlint-disable-next-line jsx-a11y/prefer-tag-over-role
                  role="option"
                  aria-selected={hit === current}
                  onClick={() => choose(hit)}
                  className="state flex min-h-12 items-center gap-3.5 rounded-tile px-3 font-medium aria-selected:bg-primary-container aria-selected:text-on-primary-container"
                >
                  {typeof hit.icon === "string" ? (
                    <span className="grid size-8 place-items-center">
                      <Icon name={hit.icon} />
                    </span>
                  ) : (
                    <AppIcon
                      name={hit.icon.name}
                      iconSvg={hit.icon.svg}
                      className="size-8 text-xs"
                    />
                  )}
                  {hit.name}
                </div>
              ))}
            </div>
          ))}
        </div>
      </div>
    </Modal>
  );
}
