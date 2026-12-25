import { Autocomplete } from "@base-ui/react/autocomplete";
import { Dialog } from "@base-ui/react/dialog";
import { useNavigate } from "@tanstack/react-router";
import { useRef, useState } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import { choose } from "../../settings";
import { useInside } from "../../shell/inside";
import { pagesFor } from "../../shell/pages";
import { useSignOut } from "../../shell/sign-out";
import type { TextId } from "../../texts/texts";
import { focusTitle } from "../../ui/title";

// The dialog itself waits for the next picture. Whoever types at once would lose
// letters.
const focusNow = (field: HTMLElement | null) => field?.focus();

// The page behind the search can have changed meanwhile.
const backTo = (element: Element | null) =>
  element instanceof HTMLElement && element.isConnected && element !== document.body
    ? element
    : focusTitle();

type Hit = { value: string; label: string; go: () => void };

/** Finds pages and things to do. Apps and files join them later. */
export default function Find({ onClose }: { onClose: () => void }) {
  const intl = useIntl();
  const navigate = useNavigate();
  const signOut = useSignOut();
  const { person } = useInside();
  const hasChosen = useRef(false);
  const [before] = useState(() => document.activeElement);
  const say = (id: TextId) => intl.formatMessage({ id });

  const groups: { value: TextId; items: Hit[] }[] = [
    {
      value: "navLabel",
      items: pagesFor(person).map(({ to, text }) => ({
        value: to,
        label: say(text),
        go: () => void navigate({ to }),
      })),
    },
    {
      value: "themeLabel",
      items: [
        { value: "theme-auto", label: say("themeAuto"), go: () => choose("theme", "") },
        { value: "theme-light", label: say("themeLight"), go: () => choose("theme", "light") },
        { value: "theme-dark", label: say("themeDark"), go: () => choose("theme", "dark") },
      ],
    },
    { value: "findActions", items: [{ value: "sign-out", label: say("signOut"), go: signOut }] },
  ];

  return (
    <Dialog.Root open onOpenChange={(open) => !open && onClose()}>
      <Dialog.Portal>
        <Dialog.Backdrop className="fixed inset-0 bg-shade" />
        <Dialog.Popup
          aria-label={say("find")}
          finalFocus={() => (hasChosen.current ? focusTitle() : backTo(before))}
          className="fixed inset-x-4 top-[12dvh] mx-auto max-w-lg overflow-hidden rounded-panel bg-page text-ink"
        >
          <Autocomplete.Root items={groups} inline open autoHighlight="always" keepHighlight>
            <Autocomplete.Input
              ref={focusNow}
              placeholder={say("findPlaceholder")}
              aria-label={say("findPlaceholder")}
              className="min-h-16 w-full border-b border-line px-6 text-lg outline-0 placeholder:text-soft"
            />
            <Autocomplete.Empty>
              <p className="p-6 text-soft">
                <FormattedMessage id="findNothing" />
              </p>
            </Autocomplete.Empty>
            <Autocomplete.List className="max-h-[50dvh] overflow-y-auto p-2 empty:hidden">
              {(group: (typeof groups)[number]) => (
                <Autocomplete.Group key={group.value} items={group.items}>
                  <Autocomplete.GroupLabel className="px-4 pt-3 pb-1 text-sm text-soft">
                    <FormattedMessage id={group.value} />
                  </Autocomplete.GroupLabel>
                  <Autocomplete.Collection>
                    {(hit: Hit) => (
                      <Autocomplete.Item
                        key={hit.value}
                        value={hit}
                        onClick={() => {
                          hasChosen.current = true;
                          onClose();
                          hit.go();
                        }}
                        className="flex min-h-12 cursor-pointer items-center rounded-field px-4 data-highlighted:bg-card"
                      >
                        {hit.label}
                      </Autocomplete.Item>
                    )}
                  </Autocomplete.Collection>
                </Autocomplete.Group>
              )}
            </Autocomplete.List>
          </Autocomplete.Root>
        </Dialog.Popup>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
